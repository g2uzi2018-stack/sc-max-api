package scnet

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// DefaultDailyActivityCode 是已知的客户端每日 Token 活动编码；
// 仅作为每日活动的辅助识别信号之一，不硬编码依赖它（跨月/跨年轮换时靠动态枚举）。
const DefaultDailyActivityCode = "8pL1aTrZ"

type publishedActivity struct {
	MarketActivityID      string `json:"marketActivityId"`
	ActivityName          string `json:"activityName"`
	ActivityDesc          string `json:"activityDesc"`
	Description           string `json:"description"`
	EventKind             string `json:"eventKind"`
	HasResource           bool   `json:"hasResource"`
	Eligible              *bool  `json:"eligible"`
	EligibilityReasonCode string `json:"eligibilityReasonCode"`
	Status                string `json:"status"`
	ActivityTime          string `json:"activityTime"`
	EndTime               string `json:"endTime"`
}

func (a publishedActivity) isDaily() bool {
	if strings.EqualFold(strings.TrimSpace(a.MarketActivityID), DefaultDailyActivityCode) {
		return true
	}
	text := strings.ToLower(a.ActivityName + " " + a.ActivityDesc + " " + a.Description)
	return strings.Contains(text, "每日") || strings.Contains(text, "每天") || strings.Contains(text, "daily")
}

// ClaimActivities 动态枚举客户端已发布福利活动并幂等领取。
//
// claimAll 为 false（自动签到默认行为）时，只自动领取每日周期性活动（如每日 3000 万 Token），
// 避免未经用户确认自动激活一次性限时大额流量包；claimAll 为 true（控制台手动一键全领）时，
// 领取全部符合条件且未领取的客户端福利活动。
//
// 领取成功判定严格以 `POST /market/coupon/redeem-status` 返回 `status == 20`（或布尔 true）为准，
// 不依赖错误文案子串匹配，防止把“已领完/已领光”误判为已领到。
func (c *Client) ClaimActivities(ctx context.Context, sess *Session, claimAll bool) (*CheckinStatus, error) {
	return c.claimActivitiesAt(ctx, sess, claimAll, time.Now())
}

func (c *Client) claimActivitiesAt(ctx context.Context, sess *Session, claimAll bool, now time.Time) (*CheckinStatus, error) {
	today := BeijingDay(now)
	activities, err := c.listClientActivities(ctx, sess)
	if err != nil {
		return &CheckinStatus{
			Day:       today,
			Status:    "error",
			CheckedAt: now.Unix(),
			Message:   err.Error(),
		}, err
	}

	out := &CheckinStatus{
		Day:       today,
		CheckedAt: now.Unix(),
	}

	var targetedCount, failedCount int
	for _, act := range activities {
		code := strings.TrimSpace(act.MarketActivityID)
		if code == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(act.EventKind), "announcement") || !act.HasResource {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(act.Status), "enable") {
			continue
		}
		if start, ok := parseBeijingTime(act.ActivityTime, false); ok && now.Before(start) {
			continue
		}
		if end, ok := parseBeijingTime(act.EndTime, true); ok && now.After(end) {
			continue
		}

		daily := act.isDaily()
		item := ActivityClaimItem{
			ActivityCode: code,
			ActivityName: strings.TrimSpace(act.ActivityName),
			Daily:        daily,
			EndTime:      strings.TrimSpace(act.EndTime),
		}

		if act.Eligible != nil && !*act.Eligible {
			item.Status = "ineligible"
			item.Message = firstNonEmpty(act.EligibilityReasonCode, "当前账号不符合参与条件")
			out.Items = append(out.Items, item)
			continue
		}
		if !claimAll && !daily {
			item.Status = "skipped"
			item.Message = "非每日周期活动（可在控制台手动一键领取）"
			out.Items = append(out.Items, item)
			continue
		}

		targetedCount++
		claimed, statusErr := c.checkRedeemStatus(ctx, sess, code)
		if statusErr == nil && claimed {
			item.Status = "already"
			item.Message = "今日已领取"
			out.AlreadyCount++
			out.Items = append(out.Items, item)
			continue
		}

		claimErr := c.claimAndRedeem(ctx, sess, code)
		// 无论 claim-and-redeem 返回成功还是异常，均复查一次 redeem-status 确认真实到账状态。
		confirmed, verifyErr := c.checkRedeemStatus(ctx, sess, code)
		if verifyErr == nil && confirmed {
			item.Status = "claimed"
			item.Message = "领取成功"
			out.ClaimedCount++
			out.Items = append(out.Items, item)
			continue
		}
		if claimErr == nil && verifyErr != nil {
			// 上游领取已返回 code=0，仅状态回查抖动：按领取成功记账。
			item.Status = "claimed"
			item.Message = "领取成功"
			out.ClaimedCount++
			out.Items = append(out.Items, item)
			continue
		}

		failedCount++
		item.Status = "failed"
		if claimErr != nil {
			item.Message = claimErr.Error()
		} else if verifyErr != nil {
			item.Message = verifyErr.Error()
		} else {
			item.Message = "领取后状态未确认为已领取"
		}
		out.Items = append(out.Items, item)
	}

	switch {
	case targetedCount == 0:
		out.Status = "no_activity"
		out.Message = "当前暂无生效中的每日 Token 活动"
	case failedCount > 0:
		out.Status = "partial"
		if out.ClaimedCount == 0 && out.AlreadyCount == 0 {
			out.Status = "error"
		}
		out.Message = fmt.Sprintf("成功 %d，已领 %d，失败 %d", out.ClaimedCount, out.AlreadyCount, failedCount)
	default:
		out.Status = "ok"
		out.SuccessDay = today
		if out.ClaimedCount > 0 {
			out.Message = fmt.Sprintf("新领取 %d 项活动福利", out.ClaimedCount)
		} else {
			out.Message = "今日福利均已领取"
		}
	}
	return out, nil
}

func (c *Client) activityHeaders() http.Header {
	return Header("hideWarning", "true")
}

func (c *Client) listClientActivities(ctx context.Context, sess *Session) ([]publishedActivity, error) {
	var all []publishedActivity
	for page := 1; page <= 10; page++ {
		raw, err := c.ACXHeaders(ctx, sess, http.MethodPost, "/operation/market/activity/published/list", nil, map[string]any{
			"activityName": "",
			"activityType": "clientActivity",
			"createBy":     "",
			"endTime":      "",
			"page":         page,
			"size":         20,
			"startTime":    "",
			"status":       "enable",
			"timeType":     "activityTime",
		}, c.activityHeaders())
		if err != nil {
			return nil, fmt.Errorf("查询客户端福利活动失败: %w", err)
		}
		var pageData struct {
			Records []publishedActivity `json:"records"`
			List    []publishedActivity `json:"list"`
			Pages   any                 `json:"pages"`
		}
		if err := DecodeJSON(raw, &pageData); err != nil {
			var direct []publishedActivity
			if err2 := DecodeJSON(raw, &direct); err2 != nil {
				return nil, fmt.Errorf("解析福利活动列表失败: %w", err)
			}
			all = append(all, direct...)
			break
		}
		rows := pageData.Records
		if len(rows) == 0 {
			rows = pageData.List
		}
		all = append(all, rows...)
		pages := intValue(pageData.Pages, 1)
		if page >= pages || len(rows) == 0 {
			break
		}
	}
	return all, nil
}

// checkRedeemStatus 查询单个活动的领取状态（status == 20 或布尔 true 代表已领取）。
func (c *Client) checkRedeemStatus(ctx context.Context, sess *Session, activityCode string) (bool, error) {
	raw, err := c.ACXHeaders(ctx, sess, http.MethodPost, "/market/coupon/redeem-status", nil, map[string]any{
		"activityCode": activityCode,
	}, c.activityHeaders())
	if err != nil {
		return false, err
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b, nil
	}
	var obj struct {
		Status any `json:"status"`
	}
	if err := DecodeJSON(raw, &obj); err != nil {
		return false, err
	}
	return anyString(obj.Status) == "20", nil
}

func (c *Client) claimAndRedeem(ctx context.Context, sess *Session, activityCode string) error {
	_, err := c.ACXHeaders(ctx, sess, http.MethodPost, "/market/coupon/claim-and-redeem", nil, map[string]any{
		"activityCode": activityCode,
	}, c.activityHeaders())
	return err
}
