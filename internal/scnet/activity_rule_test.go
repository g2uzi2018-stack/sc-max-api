package scnet

import "testing"

func TestRulePriority(t *testing.T) {
	for _, tc := range []struct{ name, desc, kind string }{
		{"开年福利", "每周限领一次", "periodic"},
		{"开年福利", "每月仅可领取一次", "periodic"},
		{"开年福利", "每日限领一次", "daily"},
		{"开年福利", "每人限领一次", "once"},
		{"开年福利", "每日零点补库存", "unknown"},
		{"每日", "领取说明", "unknown"},
		{"每日领取", "每个账号仅能领取一次", "once"},
		{"开年福利", "每自然日每位用户可领取一次", "daily"},
		{"福利", "不是每天都可以领取", "unknown"},
		{"开年福利", "每日领取已结束", "unknown"},
		{"开年福利", "并非每日都可领", "unknown"},
	} {
		a := publishedActivity{ActivityName: tc.name, ActivityDesc: tc.desc}
		if got, reason := a.classify(); got != tc.kind || reason == "" {
			t.Errorf("%s: %s, want %s", tc.desc, got, tc.kind)
		}
	}
}

func TestDailyNeedsClaimEvidence(t *testing.T) {
	for _, tc := range []struct {
		text        string
		known, want bool
	}{
		{"开年福利", false, false},
		{"每日领取，另有说明：每人仅限一次", false, false},
		{"每人每天限领1次", false, true},
		{"每天限领 1 次", false, true},
		{"每日每人限领一次", false, true},
		{"每日限领一次的活动", false, true},
		{"每日领取资格已取消", false, false},
		{"不支持每日签到", false, false},
		{"活动期间每人每日限领一次", false, true},
		{"活动期间每人仅可领取一次，每天可领一次", false, false},
		{"每人每自然日可领取一次", false, true},
		{"每日限领一次", false, true},
		{"客户端每日领取 3000 万 Token 活动", false, true},
		{"每天可领一次", false, true},
		{"Claim once per day", false, true},
		{"Daily report", false, false},
		{"非每日活动，活动期间每人限领一次", false, false},
		{"活动期间仅可领取一次，每日补库存", false, false},
		{"每日限量测试包", false, false},
		{"每天更新使用统计", false, false},
		{"不可每日领取", false, false},
		{"每日领取，活动期间每人仅限一次", true, false},
		{"每周一可领取", true, false},
		{"开年福利", true, true},
	} {
		a := publishedActivity{Description: tc.text}
		if tc.known {
			a.MarketActivityID = DefaultDailyActivityCode
		}
		kind, _ := a.classify()
		if got := kind == "daily"; got != tc.want {
			t.Errorf("%s: daily=%t, want %t", tc.text, got, tc.want)
		}
	}
}
