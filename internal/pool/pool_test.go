package pool

import (
	"testing"
	"time"

	"scnet2api/internal/scnet"
)

func acct(id, group string, failures int) *scnet.Account {
	return &scnet.Account{
		ID: id, Name: id, Group: group, Enabled: true, Failures: failures,
		APIKey: &scnet.Credential{APIKey: "sk-" + id},
	}
}

func TestPickSkipsDisabledAndNoKey(t *testing.T) {
	disabled := acct("a", "", 0)
	disabled.Enabled = false
	noKey := acct("b", "", 0)
	noKey.APIKey = nil
	s := New()
	got := s.Pick([]*scnet.Account{disabled, noKey, acct("c", "", 0)}, "", false)
	if got == nil || got.ID != "c" {
		t.Fatalf("got %+v", got)
	}
}

func TestPickRotates(t *testing.T) {
	s := New()
	accounts := []*scnet.Account{acct("a", "", 0), acct("b", "", 0)}
	first := s.Pick(accounts, "", false)
	second := s.Pick(accounts, "", false)
	if first.ID == second.ID {
		t.Fatalf("no rotation: %s %s", first.ID, second.ID)
	}
}

func TestPickGroup(t *testing.T) {
	s := New()
	accounts := []*scnet.Account{acct("a", "g1", 0), acct("b", "g2", 0)}
	if got := s.Pick(accounts, "g2", false); got == nil || got.ID != "b" {
		t.Fatalf("got %+v", got)
	}
	if got := s.Pick(accounts, "missing", false); got != nil {
		t.Fatalf("expected nil, got %+v", got)
	}
}

func TestPickPrefersFewerFailures(t *testing.T) {
	s := New()
	accounts := []*scnet.Account{acct("a", "", 3), acct("b", "", 0)}
	for i := 0; i < 4; i++ {
		if got := s.Pick(accounts, "", false); got.ID != "b" {
			t.Fatalf("picked %s", got.ID)
		}
	}
}

func TestBalanceExhausted(t *testing.T) {
	a := acct("a", "", 0)
	if BalanceExhausted(a) {
		t.Fatal("nil balance should not be exhausted")
	}
	a.Balance = &scnet.Balance{Balance: "0.00", CheckedAt: time.Now().Unix()}
	if !BalanceExhausted(a) {
		t.Fatal("fresh zero balance should be exhausted")
	}
	a.Balance.CheckedAt = time.Now().Add(-2 * BalanceStaleAfter).Unix()
	if BalanceExhausted(a) {
		t.Fatal("stale zero balance should not be exhausted")
	}
	a.Balance = &scnet.Balance{Balance: "12.5", CheckedAt: time.Now().Unix()}
	if BalanceExhausted(a) {
		t.Fatal("positive balance should not be exhausted")
	}
}

func TestPickForZeroCNYWithFreeQuotaAndModelCooldown(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, scnet.BeijingTZ)
	// a1 现金为 0 但拥有 SCNet-Max 免费额度；a2 现金为 0 且 SCNet-Max 免费额度已耗尽。
	a1 := acct("a1", "", 0)
	a1.Balance = &scnet.Balance{Balance: "0.00", Unpaid: true, CheckedAt: time.Now().Unix()}
	a1.FreeQuota = &scnet.FreeQuotaSummary{
		TotalRemain: 30000000,
		Models: []scnet.ModelQuotaGrant{
			{Model: "SCNet-Max", Total: 30000000, Remain: 25000000, ExpireTime: "2027-01-07T23:59:59", Status: "enable"},
		},
	}

	onlyFree := true
	a2 := acct("a2", "", 0)
	a2.Balance = &scnet.Balance{Balance: "0.00", CheckedAt: time.Now().Unix()}
	a2.FreeQuota = &scnet.FreeQuotaSummary{
		Models: []scnet.ModelQuotaGrant{
			{Model: "SCNet-Max", Total: 30000000, Remain: 0, OnlyFree: &onlyFree, Exhausted: true, Status: "enable"},
			{Model: "GLM-5.3-Flash", Total: 100000000, Remain: 90000000, Status: "enable"},
		},
	}

	s := New()
	// SCNet-Max（PreferPaid=true 因为 priceLabel="none"）必须优先选中拥有免费额度的 a1。
	for i := 0; i < 3; i++ {
		got := s.PickFor([]*scnet.Account{a2, a1}, PickRequest{Model: "SCNet-Max", PreferPaid: true, Now: now})
		if got == nil || got.ID != "a1" {
			t.Fatalf("expected a1 with free quota, got %+v", got)
		}
	}

	// 将 a1 在 SCNet-Max 上置入 434 冷却：
	// 1) 调用 GLM-5.3-Flash 时 a1 与 a2 均不受 SCNet-Max 冷却污染；
	// 2) 单账号 [a1] 调用 SCNet-Max 时仍能在第 3 档兜底返回 a1（不在网关层假报 nil/502），但在 Exclude 排除后返回 nil。
	s.CooldownModel("a1", "SCNet-Max", 5*time.Minute)
	if got := s.PickFor([]*scnet.Account{a1}, PickRequest{Model: "SCNet-Max", PreferPaid: true, Now: now}); got == nil || got.ID != "a1" {
		t.Fatalf("single cooling account should still fallback to a1, got %+v", got)
	}
	if got := s.PickFor([]*scnet.Account{a1}, PickRequest{Model: "SCNet-Max", PreferPaid: true, Exclude: map[string]bool{"a1": true}, Now: now}); got != nil {
		t.Fatalf("excluded account must return nil, got %+v", got)
	}
}
