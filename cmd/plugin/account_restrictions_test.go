package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	modelscope "modelscope-ratelimit/internal/ratelimit"
)

const (
	temporaryLimitAccountBody    = `{"error":{"message":"魔粒限制使用至 2026-12-18 04:01。详情请查看站内信或邮件，申诉请发邮件至 c***@modelscope.cn 并提供 UserID。","request_id":"0172ed0e-37a9-44ab-b7f5-2c4c755ec087"}}`
	blacklistedAccountBody       = `{"error":{"message":"Your account has been blacklisted due to suspicious activities, if you believe this was a mistake, feel free contact us at c***@modelscope.cn.","request_id":"7a57b6d1-844f-4071-828b-612d3ac18481"}}`
	riskyEmailAccountBody        = `{"error":{"message":"当前绑定的邮箱存在风险。请前往账号设置，更换并验证新邮箱后重试。","request_id":"9219b502-b6ae-4e88-a7d1-a0d57037ae89"}}`
	riskyEmailEnglishAccountBody = `{"error":{"message":"The email address linked to your account was flagged as a security risk. Please change your email address in Account Settings and verify the new address before trying again.","request_id":"1e427159-9cb1-425f-aef5-71caa51f4748"}}`
)

func sendUsageFailure(t *testing.T, authID, alias, body string) {
	t.Helper()
	payload, errMarshal := json.Marshal(modelscope.UsageRecord{
		Provider: "openai-compatible-alpha",
		AuthID:   authID,
		Model:    "vendor/Shared-Model",
		Alias:    alias,
		Failed:   true,
		Failure:  &modelscope.UsageFailure{StatusCode: 403, Body: body},
	})
	if errMarshal != nil {
		t.Fatalf("marshal usage record: %v", errMarshal)
	}
	if _, errHandle := handleMethod(pluginabi.MethodUsageHandle, payload); errHandle != nil {
		t.Fatalf("usage.handle returned error: %v", errHandle)
	}
}

func TestUsageHandleTemporaryLimitDisablesSharedAccountThroughRestrictionDay(t *testing.T) {
	originalStore := store
	store = modelscope.NewStore(stderrLogger{})
	t.Cleanup(func() { store = originalStore })

	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	store.SetClock(func() time.Time { return now })
	store.SetLocation(loc)
	setTestPluginConfig("alpha", "beta")
	setTestResolvedSharedRawKey()

	sharedMaskedKey := maskKey("key-shared")
	accountOf := seedAccountsCache(t, accountSummary{
		MaskedKey: sharedMaskedKey,
		Schedule:  "normal",
		Balance:   &balanceJSON{Total: 100, Available: 42},
	})

	sendUsageFailure(t, "a1", "shared-a", temporaryLimitAccountBody)

	for _, authID := range []string{"a1", "b1"} {
		disabled, reason := store.GlobalDisableState(authID, now)
		if !disabled || reason != modelscope.ReasonTemporaryLimit {
			t.Fatalf("auth %s disabled=%v reason=%q, want temporary limit", authID, disabled, reason)
		}
	}
	lastRestrictedMoment := time.Date(2026, 12, 18, 23, 59, 59, 0, loc)
	if disabled, _ := store.GlobalDisableState("a1", lastRestrictedMoment); !disabled {
		t.Fatal("temporary limit must cover the entire restriction date")
	}
	releaseAt := time.Date(2026, 12, 19, 0, 0, 0, 0, loc)
	if disabled, _ := store.GlobalDisableState("a1", releaseAt); disabled {
		t.Fatal("temporary limit must release at 00:00 after the restriction date")
	}
	if account := accountOf(sharedMaskedKey); account.Schedule != "temporary_limited" {
		t.Fatalf("account schedule = %q, want temporary_limited", account.Schedule)
	}
	if account := accountOf(sharedMaskedKey); account.ScheduleReportedUntil != "2026-12-18 04:01" {
		t.Fatalf("account scheduleReportedUntil = %q, want 2026-12-18 04:01", account.ScheduleReportedUntil)
	}
}

func TestUsageHandleRiskyEmailDisablesSharedAccountForDay(t *testing.T) {
	originalStore := store
	store = modelscope.NewStore(stderrLogger{})
	t.Cleanup(func() { store = originalStore })

	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, loc)
	store.SetClock(func() time.Time { return now })
	store.SetLocation(loc)
	setTestPluginConfig("alpha", "beta")
	setTestResolvedSharedRawKey()

	sharedMaskedKey := maskKey("key-shared")
	accountOf := seedAccountsCache(t, accountSummary{
		MaskedKey: sharedMaskedKey,
		Schedule:  "normal",
		Balance:   &balanceJSON{Total: 100, Available: 42},
	})

	sendUsageFailure(t, "a1", "shared-a", riskyEmailAccountBody)

	for _, authID := range []string{"a1", "b1"} {
		disabled, reason := store.GlobalDisableState(authID, now)
		if !disabled || reason != modelscope.ReasonRiskyEmail {
			t.Fatalf("auth %s disabled=%v reason=%q, want risky email", authID, disabled, reason)
		}
	}
	if account := accountOf(sharedMaskedKey); account.Schedule != "risky_email" {
		t.Fatalf("account schedule = %q, want risky_email", account.Schedule)
	}
	if account := accountOf(sharedMaskedKey); account.Balance == nil || account.Balance.Available != 42 {
		t.Fatalf("risky email must preserve real balance, got %+v", account.Balance)
	}
	nextDay := time.Date(2026, 12, 28, 0, 5, 0, 0, loc)
	if disabled, _ := store.GlobalDisableState("a1", nextDay); disabled {
		t.Fatal("risky email disable must be released at the next midnight")
	}
}

func TestUsageHandleBlacklistDisablesSharedAccountUntilReload(t *testing.T) {
	originalStore := store
	store = modelscope.NewStore(stderrLogger{})
	t.Cleanup(func() { store = originalStore })

	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	store.SetClock(func() time.Time { return now })
	store.SetLocation(loc)
	setTestPluginConfig("alpha", "beta")
	setTestResolvedSharedRawKey()

	sharedMaskedKey := maskKey("key-shared")
	accountOf := seedAccountsCache(t, accountSummary{
		MaskedKey: sharedMaskedKey,
		Schedule:  "normal",
		Balance:   &balanceJSON{Total: 100, Available: 42},
	})

	sendUsageFailure(t, "a1", "shared-a", blacklistedAccountBody)

	future := time.Date(2027, 12, 17, 10, 0, 0, 0, loc)
	store.PruneAll(future)
	for _, authID := range []string{"a1", "b1"} {
		disabled, reason := store.GlobalDisableState(authID, future)
		if !disabled || reason != modelscope.ReasonBlacklisted {
			t.Fatalf("auth %s disabled=%v reason=%q, want persistent blacklist", authID, disabled, reason)
		}
	}
	if account := accountOf(sharedMaskedKey); account.Schedule != "blacklisted" {
		t.Fatalf("account schedule = %q, want blacklisted", account.Schedule)
	}
	if account := accountOf(sharedMaskedKey); account.ScheduleReportedUntil != "" {
		t.Fatalf("blacklisted account scheduleReportedUntil = %q, want empty", account.ScheduleReportedUntil)
	}
}

func TestRetryableResponsesFailureRecognizesAccountRestrictions(t *testing.T) {
	for _, body := range []string{temporaryLimitAccountBody, blacklistedAccountBody, riskyEmailAccountBody, riskyEmailEnglishAccountBody} {
		if !retryableResponsesFailure(403, body) {
			t.Fatalf("403 account restriction must rotate to the next credential: %s", body)
		}
	}
	if retryableResponsesFailure(403, `{"error":{"message":"permission denied"}}`) {
		t.Fatal("ordinary 403 must keep the existing non-retryable behavior")
	}
}
