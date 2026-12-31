// Package pool 实现号池的选号策略（分组过滤 + 失败度加权轮询 + 免费 Token 额度与冷却感知）。
//
// 选号是业务策略而不是持久化细节：抽出来后 Scheduler 不持有账号列表，
// 调用方在持锁状态下把快照传进来即可。
package pool

import (
	"strconv"
	"strings"
	"time"

	"scnet2api/internal/scnet"
)

// BalanceStaleAfter 是「余额为 0 / 欠费」被判为陈旧、需要重探的时限。
//
// 免费模型或存在有效免费 Token 额度的模型不受现金零余额影响；无免费额度的计费模型在欠费时会稳定 402。
// 把陈旧的 0 当未知，避免充值后账号被永久排除在首轮调度之外。
const BalanceStaleAfter = 15 * time.Minute

// PickRequest 描述一次按分组与目标模型的选号请求。
type PickRequest struct {
	Group      string
	Model      string
	PreferPaid bool
	Exclude    map[string]bool
	Now        time.Time
}

// Scheduler 保存轮询游标与内存态冷却表，实现号池选号。
//
// 非并发安全：调用方必须在自己的写锁内使用（store 用 mu 写锁保护它）。
type Scheduler struct {
	rotate          int
	accountCooldown map[string]time.Time
	modelCooldown   map[string]time.Time
}

// New 构造调度器。
func New() *Scheduler {
	return &Scheduler{
		accountCooldown: map[string]time.Time{},
		modelCooldown:   map[string]time.Time{},
	}
}

func modelCooldownKey(accountID, modelID string) string {
	return strings.TrimSpace(accountID) + "\x00" + strings.ToLower(strings.TrimSpace(modelID))
}

// CooldownAccount 将指定账号置入短期冷却（如上游 429 限流）。
func (s *Scheduler) CooldownAccount(accountID string, d time.Duration) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" || d <= 0 {
		return
	}
	if s.accountCooldown == nil {
		s.accountCooldown = map[string]time.Time{}
	}
	s.accountCooldown[accountID] = time.Now().Add(d)
}

// CooldownModel 将指定账号在单个模型上置入短期冷却（如上游 434 模型免费额度耗尽），不影响该账号的其他模型。
func (s *Scheduler) CooldownModel(accountID, modelID string, d time.Duration) {
	accountID = strings.TrimSpace(accountID)
	modelID = strings.TrimSpace(modelID)
	if accountID == "" || modelID == "" || d <= 0 {
		return
	}
	if s.modelCooldown == nil {
		s.modelCooldown = map[string]time.Time{}
	}
	s.modelCooldown[modelCooldownKey(accountID, modelID)] = time.Now().Add(d)
}

// ClearModelCooldown 清除指定账号在特定模型上的冷却标记。
func (s *Scheduler) ClearModelCooldown(accountID, modelID string) {
	if s.modelCooldown == nil {
		return
	}
	delete(s.modelCooldown, modelCooldownKey(accountID, modelID))
}

// ClearAccountCooldowns 清除指定账号的全部冷却标记（如新签到领到免费额度或重探测确认恢复后）。
func (s *Scheduler) ClearAccountCooldowns(accountID string) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return
	}
	delete(s.accountCooldown, accountID)
	prefix := accountID + "\x00"
	for k := range s.modelCooldown {
		if strings.HasPrefix(k, prefix) {
			delete(s.modelCooldown, k)
		}
	}
}

func (s *Scheduler) isCooling(accountID, modelID string, now time.Time) bool {
	if until, ok := s.accountCooldown[accountID]; ok {
		if now.Before(until) {
			return true
		}
		delete(s.accountCooldown, accountID)
	}
	if modelID != "" {
		key := modelCooldownKey(accountID, modelID)
		if until, ok := s.modelCooldown[key]; ok {
			if now.Before(until) {
				return true
			}
			delete(s.modelCooldown, key)
		}
	}
	return false
}

// Pick 在 accounts 里按分组与健康度选一个账号；无可用账号时返回 nil。
func (s *Scheduler) Pick(accounts []*scnet.Account, group string, preferPaid bool) *scnet.Account {
	return s.PickFor(accounts, PickRequest{
		Group:      group,
		PreferPaid: preferPaid,
		Now:        time.Now(),
	})
}

// PickFor 按分组、目标模型免费额度、冷却状态与健康度选号。
//
// 三级降级策略：
//  1. 首选未冷却且目标模型额度充足（有有效免费 Token，或无免费额度限制且现金充足）的账号；
//  2. 次选未冷却但额度未知/现金零余额的账号；
//  3. 兜底选择尚未在本次请求尝试过（不在 Exclude 中）的冷却中账号，避免单账号冷却期内直接报网关 502 而吞掉上游真实 434/429 错误。
func (s *Scheduler) PickFor(accounts []*scnet.Account, req PickRequest) *scnet.Account {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	group := strings.TrimSpace(req.Group)
	model := strings.TrimSpace(req.Model)

	baseEligible := func(a *scnet.Account) bool {
		if a == nil || !a.Enabled || a.APIKey == nil || a.APIKey.APIKey == "" {
			return false
		}
		if req.Exclude != nil && req.Exclude[a.ID] {
			return false
		}
		return group == "" || strings.EqualFold(a.GroupName(), group)
	}

	// 第 1 档：未冷却 + 额度/余额匹配。
	if a := s.pick(accounts, func(a *scnet.Account) bool {
		return baseEligible(a) && !s.isCooling(a.ID, model, now) && QuotaPreferred(a, model, req.PreferPaid, now)
	}); a != nil {
		return a
	}
	// 第 2 档：未冷却（放宽余额/额度偏好）。
	if a := s.pick(accounts, func(a *scnet.Account) bool {
		return baseEligible(a) && !s.isCooling(a.ID, model, now)
	}); a != nil {
		return a
	}
	// 第 3 档：冷却兜底（仅排除本次请求已试过的账号）。
	return s.pick(accounts, baseEligible)
}

// QuotaPreferred 判断账号在目标模型上是否处于“额度健康、值得优先调度”状态。
//
// 核心不变量：只要账号在 modelID 上拥有生效且未耗尽的免费 Token 额度（remain > 0），
// 即使现金余额为 0.00 CNY 或处于 unpaid 状态，也必须视为额度充足！
func QuotaPreferred(a *scnet.Account, modelID string, preferPaid bool, now time.Time) bool {
	if a == nil {
		return false
	}
	if a.FreeQuota != nil && modelID != "" {
		remain, known, exhausted, onlyFree := a.FreeQuota.ModelState(modelID, now)
		if known {
			if !exhausted && remain > 0 {
				return true
			}
			// 明确知晓该模型免费额度已耗尽：若开启了“仅用免费额度”或现金也耗尽，则降级。
			if onlyFree || BalanceExhausted(a) {
				return false
			}
			return true
		}
	}
	if preferPaid && BalanceExhausted(a) {
		return false
	}
	return true
}

// pick 按「失败最少 + 轮询」选号。
func (s *Scheduler) pick(accounts []*scnet.Account, eligible func(*scnet.Account) bool) *scnet.Account {
	n := len(accounts)
	if n == 0 {
		return nil
	}
	var best *scnet.Account
	bestIdx := -1
	for i := 0; i < n; i++ {
		idx := (s.rotate + i) % n
		a := accounts[idx]
		if !eligible(a) {
			continue
		}
		if best == nil || a.Failures < best.Failures {
			best = a
			bestIdx = idx
		}
		if a.Failures == 0 {
			s.rotate = (idx + 1) % n
			return a
		}
	}
	if bestIdx >= 0 {
		s.rotate = (bestIdx + 1) % n
	}
	return best
}

// BalanceExhausted 报告账号是否「已知现金欠费 / 现金余额为 0」。
//
// 保守为准：只有探测过、明确 unpaid 或余额可解析为 0 且刚探过的账号才算现金耗尽。
func BalanceExhausted(a *scnet.Account) bool {
	if a == nil || a.Balance == nil {
		return false
	}
	b := a.Balance
	if b.Unpaid {
		return true
	}
	bal := strings.TrimSpace(b.Balance)
	if bal == "" {
		return false
	}
	v, err := strconv.ParseFloat(bal, 64)
	if err != nil {
		return false
	}
	if v > 0 {
		return false
	}
	if b.CheckedAt <= 0 {
		return false
	}
	return time.Since(time.Unix(b.CheckedAt, 0)) < BalanceStaleAfter
}

// NeedsProbe 报告账号余额快照是否已过期。
func NeedsProbe(a *scnet.Account, maxAge time.Duration) bool {
	if a == nil {
		return false
	}
	if a.Balance == nil || a.Balance.CheckedAt <= 0 {
		return true
	}
	return time.Since(time.Unix(a.Balance.CheckedAt, 0)) > maxAge
}
