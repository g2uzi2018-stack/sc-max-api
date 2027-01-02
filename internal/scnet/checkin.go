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
	return c.processActivities(ctx, sess, claimAll, now, DirectPolicy{})
}

type DirectPolicy struct {
	Reserve  func(day, code string) bool
	Approved func(code, name, end string) bool
}

// ClaimScheduled 只有能持久化尝试记录的调度端可自动处理非每日免费直领。
func (c *Client) ClaimScheduled(ctx context.Context, sess *Session, policy DirectPolicy) (*CheckinStatus, error) {
	return c.processActivities(ctx, sess, false, time.Now(), policy)
}

func (c *Client) processActivities(ctx context.Context, sess *Session, claimAll bool, now time.Time, policy DirectPolicy) (*CheckinStatus, error) {
	reserve := policy.Reserve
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

	var targetedCount, failedCount, dailyCount int
	var pending []int
	seen := make(map[string]bool)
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

		if seen[code] {
			continue
		}
		seen[code] = true
		kind, reason := act.classify()
		item := ActivityClaimItem{
			ActivityCode: code,
			ActivityName: strings.TrimSpace(act.ActivityName),
			Daily:        kind == "daily",
			Kind:         kind,
			Reason:       reason,
			EndTime:      strings.TrimSpace(act.EndTime),
		}

		if kind == "ineligible" {
			item.Status = "ineligible"
			item.Message = firstNonEmpty(act.EligibilityReasonCode, "当前账号不符合参与条件")
			out.Items = append(out.Items, item)
			continue
		}
		if !claimAll && act.conditional() {
			item.Status, item.Message = "skipped", "存在消费或额外操作提示，未自动领取"
			out.Items = append(out.Items, item)
			continue
		}
		approved := policy.Approved != nil && item.EndTime != "" && policy.Approved(code, item.ActivityName, item.EndTime)
		direct := !claimAll && !item.Daily && reserve != nil && act.freeDirect(approved)
		if direct {
			item.Reason = "明确免费直领，不按每日签到计数"
			if approved {
				item.Reason = "已确认本期可直领，不按每日签到计数"
			}
		}
		if !claimAll && !item.Daily && !direct {
			item.Status = "skipped"
			item.Message = "未自动领取"
			if reserve != nil {
				item.Message = "未确认免费直领或资格，未自动领取"
			}
			if kind == "unknown" {
				pending = append(pending, len(out.Items))
			}
			out.Items = append(out.Items, item)
			continue
		}

		targetedCount++
		if item.Daily {
			dailyCount++
		}
		claimed, statusErr := c.checkRedeemStatus(ctx, sess, code)
		if statusErr != nil {
			failedCount++
			item.Status = "failed"
			item.Message = "无法确认领取状态，未发起领取"
			out.Items = append(out.Items, item)
			continue
		}
		if claimed {
			item.Status = "already"
			item.Message = "上游显示已领取"
			item.RedeemState = "claimed"
			out.AlreadyCount++
			out.Items = append(out.Items, item)
			continue
		}

		if direct && !reserve(today, code) {
			targetedCount--
			item.Status, item.RedeemState = "skipped", "unclaimed"
			item.Message = "今日已尝试或无法安全记录，未再次提交"
			out.Items = append(out.Items, item)
			continue
		}
		claimErr := c.claimAndRedeem(ctx, sess, code)
		// 无论 claim-and-redeem 返回成功还是异常，均复查一次 redeem-status 确认真实到账状态。
		confirmed, verifyErr := c.checkRedeemStatus(ctx, sess, code)
		if verifyErr == nil && confirmed {
			item.Status = "claimed"
			item.RedeemState = "claimed"
			item.Message = "领取成功"
			out.ClaimedCount++
			out.Items = append(out.Items, item)
			continue
		}
		failedCount++
		item.Status = "failed"
		if direct {
			item.Message = "已尝试，未确认领取成功，今日不再自动提交"
			if verifyErr == nil {
				item.RedeemState = "unclaimed"
			}
		} else if claimErr != nil {
			item.Message = claimErr.Error()
		} else if verifyErr != nil {
			item.Message = "已提交，领取结果待核实"
		} else {
			item.Message = "领取后状态未确认为已领取"
		}
		out.Items = append(out.Items, item)
	}

	// 观察在正常领取之后执行，不占用每日任务的时间预算，也不计入签到数。
	if len(pending) > 0 {
		c.observeUnknown(ctx, sess, out, pending)
	}
	for i := range out.Items {
		if out.Items[i].RedeemState != "" {
			out.Items[i].ObservedDay = today
		}
	}
	switch {
	case targetedCount == 0 && len(out.Items) > 0:
		out.Status = "review"
		out.Message = fmt.Sprintf("发现 %d 项福利，未自动领取（周期待确认 %d 项）", len(out.Items), len(pending))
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
		if dailyCount > 0 {
			out.SuccessDay = today
		}
		if out.ClaimedCount > 0 {
			out.Message = fmt.Sprintf("新领取 %d 项活动福利", out.ClaimedCount)
		} else {
			out.Message = "目标福利已领取"
		}
	}
	return out, nil
}

func (c *Client) observeUnknown(parent context.Context, sess *Session, out *CheckinStatus, pending []int) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	// 按小时轮换，每次至多查询三项。状态从未参与自动领取准入。
	start := int(out.CheckedAt / 3600 % int64(len(pending)))
	for i := 0; i < min(3, len(pending)) && ctx.Err() == nil; i++ {
		item := &out.Items[pending[(start+i)%len(pending)]]
		claimed, err := c.checkRedeemStatus(ctx, sess, item.ActivityCode)
		switch {
		case err != nil:
			item.Message = "状态未确认，未自动领取"
		case claimed:
			item.RedeemState = "claimed"
		default:
			item.RedeemState = "unclaimed"
		}
	}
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
	switch strings.TrimSpace(string(raw)) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	var obj struct {
		ActivityCode string          `json:"activityCode"`
		Status       json.RawMessage `json:"status"`
	}
	if json.Unmarshal(raw, &obj) != nil || (obj.ActivityCode != "" && obj.ActivityCode != activityCode) {
		return false, fmt.Errorf("领取状态响应无效")
	}
	switch string(obj.Status) {
	case "20", `"20"`:
		return true, nil
	case "0", `"0"`:
		return false, nil
	default:
		return false, fmt.Errorf("领取状态未知")
	}
}

func (c *Client) claimAndRedeem(ctx context.Context, sess *Session, activityCode string) error {
	_, err := c.ACXHeaders(ctx, sess, http.MethodPost, "/market/coupon/claim-and-redeem", nil, map[string]any{
		"activityCode": activityCode,
	}, c.activityHeaders())
	return err
}
