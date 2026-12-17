package ratelimit

import (
	"testing"
	"time"
)

const (
	temporaryLimitBody = `{"error":{"message":"魔粒限制使用至 2026-12-18 04:01。详情请查看站内信或邮件，申诉请发邮件至 c***@modelscope.cn 并提供 UserID。","request_id":"0172ed0e-37a9-44ab-b7f5-2c4c755ec087"}}`
	blacklistedBody    = `{"error":{"message":"Your account has been blacklisted due to suspicious activities, if you believe this was a mistake, feel free contact us at c***@modelscope.cn.","request_id":"7a57b6d1-844f-4071-828b-612d3ac18481"}}`
)

func TestIsTemporaryLimit(t *testing.T) {
	cases := []struct {
		name       string
		statusCode int
		body       string
		want       bool
	}{
		{"线上实测文案", 403, temporaryLimitBody, true},
		{"只认 403", 429, temporaryLimitBody, false},
		{"普通 403 不误判", 403, `{"error":{"message":"permission denied"}}`, false},
		{"黑名单不误判", 403, blacklistedBody, false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := IsTemporaryLimit(testCase.statusCode, testCase.body); got != testCase.want {
				t.Fatalf("IsTemporaryLimit(%d, %q) = %v, want %v", testCase.statusCode, testCase.body, got, testCase.want)
			}
		})
	}
}

func TestApplyTemporaryLimitDisablesThroughRestrictionDay(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	s, _ := newTestStore(now)
	s.SetLocation(loc)
	s.Reconfigure(cfgWith("modelscope"))

	s.ApplyRateLimit("auth-1", "Qwen-72B", nil, 403, temporaryLimitBody, now)

	for _, at := range []time.Time{
		now,
		time.Date(2026, 12, 18, 23, 59, 59, 0, loc),
	} {
		disabled, reason := s.GlobalDisableState("auth-1", at)
		if !disabled || reason != ReasonTemporaryLimit {
			t.Fatalf("at %s disabled=%v reason=%q, want temporary limit", at, disabled, reason)
		}
	}
	view := s.Snapshot(now)["auth-1"]
	reportedUntil := time.Date(2026, 12, 18, 4, 1, 0, 0, loc)
	wantUntil := time.Date(2026, 12, 19, 0, 0, 0, 0, loc)
	if !view.GlobalDisabled || !view.GlobalUntil.Equal(wantUntil) || !view.GlobalReportedUntil.Equal(reportedUntil) {
		t.Fatalf("snapshot = %+v, want server until %s and release %s", view, reportedUntil, wantUntil)
	}
	disabled, reason, until := s.GlobalDisableDetails("auth-1", now)
	if !disabled || reason != ReasonTemporaryLimit || !until.Equal(wantUntil) {
		t.Fatalf("details = (%v, %q, %s), want temporary limit until %s", disabled, reason, until, wantUntil)
	}
	if got := s.GlobalReportedUntil("auth-1", now); !got.Equal(reportedUntil) {
		t.Fatalf("reported until = %s, want %s", got, reportedUntil)
	}

	releaseAt := wantUntil
	if disabled, _ := s.GlobalDisableState("auth-1", releaseAt); disabled {
		t.Fatal("temporary limit must be released at 00:00 after the restricted day")
	}
	s.PruneAll(releaseAt)
	if _, ok := s.Snapshot(releaseAt)["auth-1"]; ok {
		t.Fatal("expired temporary limit state must be pruned")
	}
}

func TestTemporaryLimitExtendsExistingDailyDisable(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, loc)
	s, _ := newTestStore(now)
	s.SetLocation(loc)
	s.Reconfigure(cfgWith("modelscope"))

	s.ApplyRateLimit("auth-1", "Qwen-72B", nil, 429, insufficientBalanceBody, now)
	s.ApplyRateLimit("auth-1", "Qwen-72B", nil, 403, temporaryLimitBody, now.Add(time.Hour))

	at := time.Date(2026, 12, 18, 12, 0, 0, 0, loc)
	if disabled, reason := s.GlobalDisableState("auth-1", at); !disabled || reason != ReasonTemporaryLimit {
		t.Fatalf("at %s disabled=%v reason=%q, want extended temporary limit", at, disabled, reason)
	}
}

func TestIsBlacklisted(t *testing.T) {
	cases := []struct {
		name       string
		statusCode int
		body       string
		want       bool
	}{
		{"线上实测文案", 403, blacklistedBody, true},
		{"大小写不敏感", 403, `{"error":{"message":"ACCOUNT HAS BEEN BLACKLISTED DUE TO SUSPICIOUS ACTIVITIES"}}`, true},
		{"只认 403", 429, blacklistedBody, false},
		{"普通黑名单提及不足以误判", 403, `{"error":{"message":"blacklisted content is not allowed"}}`, false},
		{"临时限制不误判", 403, temporaryLimitBody, false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := IsBlacklisted(testCase.statusCode, testCase.body); got != testCase.want {
				t.Fatalf("IsBlacklisted(%d, %q) = %v, want %v", testCase.statusCode, testCase.body, got, testCase.want)
			}
		})
	}
}

func TestApplyBlacklistDisablesUntilPluginReload(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	s, _ := newTestStore(now)
	s.SetLocation(loc)
	s.Reconfigure(cfgWith("modelscope"))

	s.ApplyRateLimit("auth-1", "Qwen-72B", nil, 403, blacklistedBody, now)

	future := time.Date(2027, 12, 17, 10, 0, 0, 0, loc)
	s.PruneAll(future)
	disabled, reason := s.GlobalDisableState("auth-1", future)
	if !disabled || reason != ReasonBlacklisted {
		t.Fatalf("disabled=%v reason=%q after PruneAll, want persistent blacklist", disabled, reason)
	}
	view := s.Snapshot(future)["auth-1"]
	if !view.GlobalDisabled || view.GlobalReason != ReasonBlacklisted || !view.GlobalUntil.IsZero() {
		t.Fatalf("snapshot = %+v, want persistent blacklist without expiry", view)
	}
	disabled, reason, until := s.GlobalDisableDetails("auth-1", future)
	if !disabled || reason != ReasonBlacklisted || !until.IsZero() {
		t.Fatalf("details = (%v, %q, %s), want persistent blacklist", disabled, reason, until)
	}
	if got := s.GlobalReportedUntil("auth-1", future); !got.IsZero() {
		t.Fatalf("blacklist reported until = %s, want zero", got)
	}
}

func TestBlacklistOverridesTemporaryLimit(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	s, _ := newTestStore(now)
	s.SetLocation(loc)
	s.Reconfigure(cfgWith("modelscope"))

	s.ApplyRateLimit("auth-1", "Qwen-72B", nil, 403, temporaryLimitBody, now)
	s.ApplyRateLimit("auth-1", "Qwen-72B", nil, 403, blacklistedBody, now.Add(time.Minute))

	disabled, reason := s.GlobalDisableState("auth-1", now.Add(48*time.Hour))
	if !disabled || reason != ReasonBlacklisted {
		t.Fatalf("disabled=%v reason=%q, want blacklist to take precedence", disabled, reason)
	}
}
