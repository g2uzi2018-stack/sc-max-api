package scnet

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestClaimActivitiesIdempotentAndSoldOutGuard(t *testing.T) {
	var dailyClaimed atomic.Bool
	var soldOutTries atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)

		switch r.URL.Path {
		case "/acx/operation/market/activity/published/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "0",
				"data": map[string]any{
					"pages": 1,
					"records": []map[string]any{
						{
							"marketActivityId": "ACT_DAILY_NEW",
							"activityName":     "客户端每日领取Token活动",
							"hasResource":      true,
							"eligible":         true,
							"status":           "enable",
							"activityTime":     "2026-01-01 00:00:00",
							"endTime":          "2027-12-31 23:59:59",
						},
						{
							"marketActivityId": "ACT_ONETIME",
							"activityName":     "新客一次性流量包",
							"hasResource":      true,
							"eligible":         true,
							"status":           "enable",
						},
						{
							"marketActivityId": "ACT_SOLDOUT",
							"activityName":     "每日限领一次的限量测试包",
							"hasResource":      true,
							"eligible":         true,
							"status":           "enable",
						},
					},
				},
			})
		case "/acx/market/coupon/redeem-status":
			code := str(body["activityCode"])
			st := 0
			if code == "ACT_DAILY_NEW" && dailyClaimed.Load() {
				st = 20
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "0",
				"data": map[string]any{"status": st, "activityCode": code},
			})
		case "/acx/market/coupon/claim-and-redeem":
			code := str(body["activityCode"])
			if code == "ACT_DAILY_NEW" {
				dailyClaimed.Store(true)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "0", "msg": "success"})
				return
			}
			if code == "ACT_SOLDOUT" {
				soldOutTries.Add(1)
				// 模拟包含“已领完”的失败文案：绝不能误判为“已领取”！
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "5001", "msg": "今日名额已领完"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "0"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient()
	client.WebOrigin = srv.URL
	sess := &Session{Cookie: "Token=abc", AccessJWT: "jwt-1", IssuedAt: time.Now().Unix()}
	fixedNow := time.Date(2026, 12, 31, 12, 0, 0, 0, BeijingTZ)

	st, err := client.claimActivitiesAt(context.Background(), sess, false, fixedNow)
	if err != nil {
		t.Fatalf("claimActivitiesAt err: %v", err)
	}
	// ACT_DAILY_NEW 应被领取成功，ACT_ONETIME 应被跳过，ACT_SOLDOUT 因“已领完”未变为 status=20 应标为 failed（使 SuccessDay 为空以便后续重试）。
	if st.ClaimedCount != 1 || st.Status != "partial" || st.SuccessDay != "" {
		t.Fatalf("unexpected checkin status: %+v", st)
	}
	if soldOutTries.Load() != 1 {
		t.Fatalf("soldOutTries=%d", soldOutTries.Load())
	}

	// 第二次调用：ACT_DAILY_NEW 已是 status=20，直接计入 AlreadyCount。
	st2, err := client.claimActivitiesAt(context.Background(), sess, false, fixedNow)
	if err != nil || st2.AlreadyCount != 1 || st2.ClaimedCount != 0 {
		t.Fatalf("second run unexpected: %+v err=%v", st2, err)
	}
}

func TestFetchFreeQuotaAndModelState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/acx/charge/account/llmapi/resource/list/statistics":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "200", // 覆盖 code="200" 兼容性
				"data": map[string]any{
					"totalBalance":       "129973842",
					"totalPurchaseCount": "130000000",
					"totalUsed":          "26158",
					"pages":              1,
					"records": []map[string]any{
						{
							"id":            "r1",
							"resourceId":    "SCNet-Max",
							"purchaseCount": "30000000",
							"balance":       "29973842",
							"unit":          "MTOKENS",
							"expireTime":    "2027-01-07T23:59:59",
							"status":        "enable",
						},
						{
							"id":            "r2",
							"resourceId":    "GLM-5.3-Flash",
							"purchaseCount": "100000000",
							"balance":       "0",
							"expireTime":    "2027-01-30T23:59:59",
							"status":        "enable",
						},
					},
				},
			})
		case "/acx/llm/account/model/free-quota/query":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "0",
				"data": []map[string]any{
					{"modelName": "SCNet-Max", "enabled": true, "exhausted": false},
					{"modelName": "GLM-5.3-Flash", "enabled": true, "exhausted": true},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient()
	client.WebOrigin = srv.URL
	sess := &Session{Cookie: "Token=abc", AccessJWT: "jwt-1", IssuedAt: time.Now().Unix()}

	fq, err := client.FetchFreeQuota(context.Background(), sess, "acct-1")
	if err != nil {
		t.Fatalf("FetchFreeQuota err: %v", err)
	}
	if fq.TotalRemain != 129973842 || len(fq.Models) != 2 {
		t.Fatalf("unexpected summary: %+v", fq)
	}

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, BeijingTZ)
	rem, known, exh, onlyFree := fq.ModelState("SCNet-Max", now)
	if !known || exh || !onlyFree || rem != 29973842 {
		t.Fatalf("SCNet-Max state: rem=%d known=%v exh=%v onlyFree=%v", rem, known, exh, onlyFree)
	}
	rem2, known2, exh2, onlyFree2 := fq.ModelState("GLM-5.3-Flash", now)
	if !known2 || !exh2 || !onlyFree2 || rem2 != 0 {
		t.Fatalf("GLM-5.3-Flash state: rem=%d known=%v exh=%v onlyFree=%v", rem2, known2, exh2, onlyFree2)
	}
}

func TestHTTPError434Classification(t *testing.T) {
	e := &HTTPError{Status: 434, Body: []byte(`{"error":{"message":"当前模型的免费额度已用尽或过期"}}`)}
	if !e.FreeQuotaExhausted() || !e.Retryable() || e.BalanceExhausted() {
		t.Fatalf("434 classification wrong: free=%v retry=%v bal=%v", e.FreeQuotaExhausted(), e.Retryable(), e.BalanceExhausted())
	}
}
