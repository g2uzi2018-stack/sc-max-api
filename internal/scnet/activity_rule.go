package scnet

import (
	"regexp"
	"strings"
	"time"
)

const (
	dailyPeriod = `每(自然日|日|天)`
	perPerson   = `(每人|每[个位]?用户|每个?账号)?`
)

// 仅接受完整的直领说明；名称含福利、零元试用或未领取均不构成免费证据。
func (a publishedActivity) freeDirect(approved bool) bool {
	if (a.Eligible == nil && !approved) || (a.Eligible != nil && !*a.Eligible) || a.EligibilityReasonCode != "" {
		return false
	}
	if a.ActivityTime != "" {
		if _, ok := parseBeijingTime(a.ActivityTime, false); !ok {
			return false
		}
	}
	if a.EndTime != "" {
		if _, ok := parseBeijingTime(a.EndTime, true); !ok {
			return false
		}
	}
	if notDaily.MatchString(strings.ToLower(a.ActivityName)) || conflictingTitle.MatchString(a.ActivityName) {
		return false
	}
	if approved {
		text := strings.ToLower(a.ActivityDesc + "\n" + a.Description)
		return !conflictingTitle.MatchString(text) && !notDaily.MatchString(text)
	}
	matched := false
	for i, field := range []string{a.ActivityName, a.ActivityDesc, a.Description} {
		text := strings.TrimRight(strings.TrimSpace(field), "。！!")
		switch text {
		case "免费直接领取", "可直接免费领取", "直接免费领取", "免费一键领取", "一键免费领取", "免费领取，无需任何条件":
			matched = true
		case "":
		default:
			if i != 0 {
				return false
			}
		}
	}
	return matched
}

var unsafeBenefit = regexp.MustCompile(`(?i)付|费率|购|金额|款|钱|[0-9] *元|价|额度抵|积分|扣|兑|充值|消费|开通|订|续|试用|会员|任务|邀请|分享|绑定|实名|抽奖|签约|激活|禁止|需要|完成|后领|pay|purchase|subscribe|trial|[$¥￥]`)

var conflictingTitle = regexp.MustCompile(`(?i)非免费|不免费|不可|不能|无法|限时试|有偿|收费|需先|仅限|not free|paid|requires`)

func (a publishedActivity) conditional() bool {
	return unsafeBenefit.MatchString(a.ActivityName + "\n" + a.ActivityDesc + "\n" + a.Description)
}

// 活动存续时间、额度有效期和领取状态均不是周期证据。
var (
	dailyClaim = regexp.MustCompile(dailyPeriod + ` *` + perPerson + ` *(仅可|可以|可|能|限|最多可?|仅限)? *` +
		`(领取|领 *[一1] *次|签到|领用|领[0-9]+)|\b(claim daily|daily claim|claim once per day|daily check[- ]?in)\b`)
	notDaily = regexp.MustCompile(`(非|不|不能|不可|无法|不是|不支持|禁止|不得|无需|取消) *` + perPerson + dailyPeriod +
		`|` + dailyPeriod + ` *(不可|禁止|不能|无法|不支持)|已取消|已下线|已结束|\b(not daily|cannot claim|do not claim)\b`)
	onceClaim     = regexp.MustCompile(`一次性|(仅可|仅能|只能|只可|最多可?|仅限|限) *(领取|领|参与)? *[一1] *次|\b(one[- ]time|once per account)\b`)
	periodicClaim = regexp.MustCompile(`每(周|星期|月|季度|年|[0-9一二三四五六七八九十两]+天)|\b(weekly|monthly)\b`)
)

func (a publishedActivity) classify() (kind, reason string) {
	if a.Eligible != nil && !*a.Eligible {
		return "ineligible", "不符合参与条件"
	}
	// 分字段匹配，防止名称末尾的“每日”和描述开头的“领取”拼成虚假规则。
	var parts []string
	for _, field := range []string{a.ActivityName, a.ActivityDesc, a.Description} {
		parts = append(parts, strings.ToLower(strings.Join(strings.Fields(field), " ")))
	}
	text := strings.Join(parts, "\n")
	// 先剔除“每日限领一次”这样的完整短语，再检查独立的总次数限制。
	rest := dailyClaim.ReplaceAllString(text, " ")
	switch {
	case notDaily.MatchString(text):
		return "unknown", "存在否定规则，不自动领取"
	case periodicClaim.MatchString(text):
		return "periodic", "存在其他周期限制，不按每日领取"
	case onceClaim.MatchString(rest):
		return "once", "有一次性或单次限制，需手动领取"
	case rest != text:
		return "daily", "文案明确每日领取或签到"
	case strings.EqualFold(strings.TrimSpace(a.MarketActivityID), DefaultDailyActivityCode):
		return "daily", "已知每日活动"
	default:
		return "unknown", "未找到明确领取周期"
	}
}

// CompareObservations 只比较同账号、同活动、同截止时间的记录，绝不改变领取权限。
func (c *CheckinStatus) CompareObservations(previous *CheckinStatus) {
	if c == nil || previous == nil {
		return
	}
	old := make(map[string]ActivityClaimItem, len(previous.Items))
	for _, item := range previous.Items {
		old[item.ActivityCode] = item
	}
	yesterday := BeijingDay(time.Unix(c.CheckedAt, 0).Add(-24 * time.Hour))
	for i := range c.Items {
		item := &c.Items[i]
		prev, ok := old[item.ActivityCode]
		if !ok || prev.EndTime != item.EndTime || item.Kind != "unknown" {
			continue
		}
		day := firstNonEmpty(prev.ObservedDay, previous.Day)
		if prev.ChangeDay == c.Day {
			item.ChangeDay = c.Day
		}
		if prev.RedeemState == "claimed" && day == yesterday && item.RedeemState == "unclaimed" {
			item.ChangeDay = c.Day
		}
		// 未轮到或查询失败时，保留带日期的最近观察；不能将其当作本次结果。
		if item.RedeemState == "" && prev.RedeemState != "" {
			item.RedeemState, item.ObservedDay = prev.RedeemState, day
		}
	}
}
