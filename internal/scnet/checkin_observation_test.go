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

// Replies are synthetic. No real sessions, platform traffic or persistent storage.
func runCheck(t *testing.T, activities []publishedActivity, all bool, replies ...any) (*CheckinStatus, int, int) {
	return runReservedCheck(t, activities, all, nil, replies...)
}

func runReservedCheck(t *testing.T, activities []publishedActivity, all bool, reserve func(string, string) bool, replies ...any) (*CheckinStatus, int, int) {
	t.Helper()
	var reads, writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data any
		switch r.URL.Path {
		case "/acx/operation/market/activity/published/list":
			data = map[string]any{"records": activities, "pages": 1}
		case "/acx/market/coupon/redeem-status":
			i := int(reads.Add(1)) - 1
			if i >= len(replies) {
				http.Error(w, "no response", 503)
				return
			}
			data = replies[i]
		case "/acx/market/coupon/claim-and-redeem":
			writes.Add(1)
		default:
			t.Error("unexpected request")
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	defer srv.Close()
	client := NewClient()
	client.WebOrigin = srv.URL
	st, err := client.processActivities(context.Background(), &Session{Cookie: "test", AccessJWT: "test"}, all, time.Now(), DirectPolicy{Reserve: reserve})
	if err != nil {
		t.Fatal(err)
	}
	return st, int(reads.Load()), int(writes.Load())
}

func benefit(name string) publishedActivity {
	return publishedActivity{MarketActivityID: name, ActivityName: name, Status: "enable", HasResource: true}
}

func TestDirectGate(t *testing.T) {
	yes, no := true, false
	a := benefit("开年福利")
	a.ActivityDesc = "免费直接领取"
	a.Eligible = &yes
	for _, tc := range []struct {
		name, desc, extra string
		eligible          *bool
	}{
		{"开年福利", "", "", &yes}, {"开年福利", "免费直接领取", "需邀请好友", &yes}, {"购买后福利", "免费直接领取", "", &yes}, {"开通会员每日领取", "免费直接领取", "", &yes}, {"开年福利", "非免费直接领取", "", &yes}, {"开年福利", "免费直接领取", "", nil}, {"开年福利", "免费直接领取", "", &no}, {"开年福利", "免费直接领取", "自动续订", &yes},
	} {
		b := benefit(tc.name)
		b.ActivityDesc, b.Description, b.Eligible = tc.desc, tc.extra, tc.eligible
		_, _, w := runReservedCheck(t, []publishedActivity{b}, false, func(string, string) bool { return true }, false, true)
		if w != 0 {
			t.Errorf("unsafe claim: %s", tc.name)
		}
	}
	for _, tc := range []struct {
		reply  any
		permit bool
		writes int
	}{{true, true, 0}, {nil, true, 0}, {false, false, 0}, {false, true, 1}} {
		n := 0
		st, _, w := runReservedCheck(t, []publishedActivity{a, a}, false, func(day, code string) bool { n++; return tc.permit }, tc.reply, true)
		if w != tc.writes || st.ClaimedCount != w || st.SuccessDay != "" || n > 1 || tc.reply != false && n != 0 {
			t.Error("incorrect preflight, reservation or confirmation")
		}
	}
}

func TestUnknownObserveWithoutClaim(t *testing.T) {
	for _, reply := range []any{true, false, nil, map[string]int{"status": 20}, map[string]int{"status": 0}} {
		st, r, w := runCheck(t, []publishedActivity{benefit("开年福利")}, false, reply)
		if st.Status != "review" || r != 1 || w != 0 || st.SuccessDay != "" || st.AlreadyCount != 0 || st.ClaimedCount != 0 {
			t.Errorf("status=%s reads=%d writes=%d", st.Status, r, w)
		}
	}
}

func TestCheckinRequiresValidStatus(t *testing.T) {
	a := []publishedActivity{benefit("每日领取")}
	for _, reply := range []any{nil, map[string]int{}, map[string]int{"status": 99}, map[string]float64{"status": 0.1}, map[string]any{"status": 0, "activityCode": "another"}} {
		st, _, w := runCheck(t, a, false, reply)
		if st.Status != "error" || w != 0 {
			t.Errorf("invalid status: %s writes=%d", st.Status, w)
		}
	}
	st, _, w := runCheck(t, a, false)
	if st.Status != "error" || w != 0 {
		t.Error("failed preflight allowed claim")
	}
	st, _, w = runCheck(t, a, false, false)
	if st.ClaimedCount != 0 || st.SuccessDay != "" || w != 1 {
		t.Error("failed confirmation counted as success")
	}
}

func TestCheckinModes(t *testing.T) {
	items := []publishedActivity{benefit("开年福利"), benefit("一次性流量包"), benefit("每周一领取"), benefit("每日领取"), benefit("未开放")}
	no := false
	items[4].Eligible = &no
	st, r, w := runCheck(t, items, false, false, true, true)
	for i, kind := range []string{"unknown", "once", "periodic", "daily", "ineligible"} {
		if len(st.Items) != len(items) || st.Items[i].Kind != kind || (st.Items[i].Status == "claimed") != (kind == "daily") {
			t.Fatal("wrong automatic target")
		}
	}
	if st.Status != "ok" || st.ClaimedCount != 1 || st.AlreadyCount != 0 || r != 3 || w != 1 || st.SuccessDay == "" {
		t.Errorf("mixed: %s r=%d w=%d", st.Status, r, w)
	}
	st, r, w = runCheck(t, items[:2], true, false, true, true)
	if st.ClaimedCount != 1 || st.AlreadyCount != 1 || st.SuccessDay != "" || r != 3 || w != 1 {
		t.Error("manual benefits must not mark daily done")
	}
	st, r, w = runCheck(t, nil, false)
	if st.Status != "no_activity" || r+w != 0 {
		t.Error("empty list")
	}
}

func TestObservationBudgetAndDedup(t *testing.T) {
	items := []publishedActivity{benefit("a"), benefit("b"), benefit("c"), benefit("d"), benefit("d")}
	st, r, w := runCheck(t, items, false, true, false, nil)
	if len(st.Items) != 4 || r != 3 || w != 0 || st.Status != "review" {
		t.Fatalf("items=%d reads=%d writes=%d", len(st.Items), r, w)
	}
	st, r, w = runCheck(t, []publishedActivity{benefit("每日领取"), benefit("每日领取")}, false, map[string]string{"status": "0"}, map[string]string{"status": "20"})
	if len(st.Items) != 1 || r != 2 || w != 1 || st.ClaimedCount != 1 {
		t.Fatal("duplicate activity or bad status parsing")
	}
}

func TestCompareOnlyAdjacentObservations(t *testing.T) {
	now := time.Date(2027, 1, 1, 16, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ code, end, day, state, want string }{
		{"winter", "", "2027-01-01", "unclaimed", "2027-01-02"},
		{"winter", "", "2027-01-01", "", ""},
		{"winter", "", "2027-01-02", "unclaimed", ""},
		{"winter", "", "2026-12-31", "unclaimed", ""},
		{"winter", "changed", "2027-01-01", "unclaimed", ""},
		{"other", "", "2027-01-01", "unclaimed", ""},
	} {
		prev := &CheckinStatus{Day: tc.day, Items: []ActivityClaimItem{{ActivityCode: tc.code, EndTime: tc.end, RedeemState: "claimed"}}}
		cur := &CheckinStatus{Day: BeijingDay(now), CheckedAt: now.Unix(), Items: []ActivityClaimItem{{ActivityCode: "winter", Kind: "unknown", RedeemState: tc.state}}}
		cur.CompareObservations(prev)
		if cur.Items[0].ChangeDay != tc.want {
			t.Errorf("day=%s: unexpected transition", tc.day)
		}
		if tc.state == "" && (cur.Items[0].ObservedDay != tc.day || cur.Items[0].RedeemState != "claimed") {
			t.Error("prior observation lost on lookup failure")
		}
	}
}
