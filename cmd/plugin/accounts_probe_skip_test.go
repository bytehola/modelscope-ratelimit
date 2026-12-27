package main

import (
	"strings"
	"testing"
	"time"

	modelscope "modelscope-ratelimit/internal/ratelimit"
)

// TestUnauthorizedMaskedKeys 守住不再探测的长期死号集合：unauthorized 与 blacklisted 进集合；
// exhausted / unverified / risky_email / temporary_limited 不进，因为它们仍依赖余额或时间边界判断恢复。
func TestUnauthorizedMaskedKeys(t *testing.T) {
	seedAccountsCache(t,
		accountSummary{MaskedKey: "masked-live", Schedule: "normal"},
		accountSummary{MaskedKey: "masked-dead", Schedule: "unauthorized"},
		accountSummary{MaskedKey: "masked-blacklisted", Schedule: "blacklisted"},
		accountSummary{MaskedKey: "masked-empty", Schedule: "exhausted"},
		accountSummary{MaskedKey: "masked-unverified", Schedule: "unverified"},
		accountSummary{MaskedKey: "masked-risky-email", Schedule: "risky_email"},
		accountSummary{MaskedKey: "masked-temporary", Schedule: "temporary_limited"},
	)

	dead := permanentlyDisabledMaskedKeys()
	if len(dead) != 2 {
		t.Fatalf("permanentlyDisabledMaskedKeys() = %v, want unauthorized and blacklisted accounts", dead)
	}
	if _, ok := dead["masked-dead"]; !ok {
		t.Fatalf("permanentlyDisabledMaskedKeys() = %v, want masked-dead", dead)
	}
	if _, ok := dead["masked-blacklisted"]; !ok {
		t.Fatalf("permanentlyDisabledMaskedKeys() = %v, want masked-blacklisted", dead)
	}
}

// TestRefreshAccountsCacheSkipsUnauthorizedAccounts 守住判死的凭据不再被后台探测：每 30 分钟的
// 缓存刷新不该再打密钥失效或永久黑名单账号的余额与限流，直接把现有快照沿用下去。要重探只能走
// 全量取数（reconfigure，或管理中心"全部签到"触发的 clearAllCaches + 全量刷新）。
func TestRefreshAccountsCacheSkipsUnauthorizedAccounts(t *testing.T) {
	originalStore := store
	store = modelscope.NewStore(stderrLogger{})
	originalCfg := pluginCfg
	originalResolved := getResolved()
	t.Cleanup(func() {
		store = originalStore
		pluginCfg = originalCfg
		resolvedMu.Lock()
		resolvedCache = originalResolved
		resolvedMu.Unlock()
	})

	const (
		liveAuthID         = "a1"
		liveRawKey         = "ms-key-live-AAAA"
		deadAuthID         = "a2"
		deadRawKey         = "ms-key-dead-BBBB"
		blacklistedAuthID  = "a3"
		blacklistedRawKey  = "ms-key-blacklisted-CCCC"
		alphaSite          = "https://alpha.example"
		deadBalance        = 42
		blacklistedBalance = 24
		liveBalance        = 77
	)
	routes := map[string]map[string]string{"alpha": {"probe-model": "vendor/Probe-Model"}}
	resolvedMu.Lock()
	resolvedCache = resolvedEntry{
		masked: map[string]string{
			liveAuthID: maskKey(liveRawKey), deadAuthID: maskKey(deadRawKey), blacklistedAuthID: maskKey(blacklistedRawKey),
		},
		raw: map[string]string{
			liveAuthID: liveRawKey, deadAuthID: deadRawKey, blacklistedAuthID: blacklistedRawKey,
		},
		siteBase: map[string]string{
			liveAuthID: alphaSite, deadAuthID: alphaSite, blacklistedAuthID: alphaSite,
		},
		baseURL: map[string]string{
			liveAuthID: alphaSite + "/v1", deadAuthID: alphaSite + "/v1", blacklistedAuthID: alphaSite + "/v1",
		},
		routeToName:    routes,
		nameToRoute:    withRouteIndex(routes),
		providerOrder:  map[string][]string{"alpha": {liveAuthID, deadAuthID, blacklistedAuthID}},
		dedupedAuthIDs: []string{liveAuthID, deadAuthID, blacklistedAuthID},
		at:             time.Now(),
	}
	resolvedMu.Unlock()
	pluginCfg = &modelscope.Config{
		Providers:     []string{"alpha"},
		HostBaseURL:   "http://127.0.0.1:1",
		ManagementKey: "test-management-key",
	}
	store.Reconfigure(pluginCfg)

	probes := stubRefreshBalanceHTTP(t, liveBalance, 100)
	seedAccountsCache(t,
		accountSummary{MaskedKey: maskKey(liveRawKey), Schedule: "normal", Balance: &balanceJSON{Total: 100, Available: 1}},
		accountSummary{MaskedKey: maskKey(deadRawKey), Schedule: "unauthorized", Balance: &balanceJSON{Total: 100, Available: deadBalance}},
		accountSummary{MaskedKey: maskKey(blacklistedRawKey), Schedule: "blacklisted", Balance: &balanceJSON{Total: 100, Available: blacklistedBalance}},
	)

	fresh := refreshAccountsCache(getResolved())

	seen := probes.snapshot()
	for _, cookie := range seen {
		if strings.Contains(cookie, deadRawKey) || strings.Contains(cookie, blacklistedRawKey) {
			t.Fatalf("长期死号不该再被后台探测，实际请求: %s", cookie)
		}
	}
	if len(seen) == 0 {
		t.Fatal("仍然可用的账号必须照常刷新余额")
	}
	for _, cookie := range seen {
		if !strings.Contains(cookie, liveRawKey) {
			t.Fatalf("只有可用账号该被探测，实际请求: %s", cookie)
		}
	}

	live := accountByMask(t, fresh, maskKey(liveRawKey))
	if live.Schedule != "normal" || live.Balance == nil || live.Balance.Available != liveBalance {
		t.Fatalf("可用账号应拿到新余额: %+v", live)
	}
	dead := accountByMask(t, fresh, maskKey(deadRawKey))
	if dead.Schedule != "unauthorized" {
		t.Fatalf("密钥失效状态被改动: %q, want %q", dead.Schedule, "unauthorized")
	}
	if dead.Balance == nil || dead.Balance.Available != deadBalance {
		t.Fatalf("密钥失效账号应沿用现有快照: %+v", dead.Balance)
	}
	blacklisted := accountByMask(t, fresh, maskKey(blacklistedRawKey))
	if blacklisted.Schedule != "blacklisted" {
		t.Fatalf("黑名单状态被改动: %q, want blacklisted", blacklisted.Schedule)
	}
	if blacklisted.Balance == nil || blacklisted.Balance.Available != blacklistedBalance {
		t.Fatalf("黑名单账号应沿用现有快照: %+v", blacklisted.Balance)
	}
}

func accountByMask(t *testing.T, accounts []accountSummary, maskedKey string) accountSummary {
	t.Helper()
	for _, account := range accounts {
		if account.MaskedKey == maskedKey {
			return account
		}
	}
	t.Fatalf("account %s not found in refreshed accounts cache", maskedKey)
	return accountSummary{}
}
