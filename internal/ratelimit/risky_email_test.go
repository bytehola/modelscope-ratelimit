package ratelimit

import (
	"testing"
	"time"
)

// riskyEmailBody 是线上实测的 403 文案：账号当前绑定的邮箱存在风险，需要更换并验证新邮箱。
const riskyEmailBody = `{"error":{"message":"当前绑定的邮箱存在风险。请前往账号设置，更换并验证新邮箱后重试。","request_id":"9219b502-b6ae-4e88-a7d1-a0d57037ae89"}}`

// riskyEmailEnglishBody 是同一个账号级条件的英文线上文案。
const riskyEmailEnglishBody = `{"error":{"message":"The email address linked to your account was flagged as a security risk. Please change your email address in Account Settings and verify the new address before trying again.","request_id":"1e427159-9cb1-425f-aef5-71caa51f4748"}}`

func TestIsRiskyEmail(t *testing.T) {
	cases := []struct {
		name       string
		statusCode int
		body       string
		want       bool
	}{
		{"线上实测文案", 403, riskyEmailBody, true},
		{"英文线上实测文案", 403, riskyEmailEnglishBody, true},
		{"英文大小写不敏感", 403, `{"error":{"message":"EMAIL ADDRESS LINKED TO YOUR ACCOUNT WAS FLAGGED AS A SECURITY RISK."}}`, true},
		{"只保留核心提示", 403, `{"error":{"message":"当前绑定的邮箱存在风险，请更换并验证新邮箱。"}}`, true},
		{"只认 403", 429, riskyEmailBody, false},
		{"401 归密钥失效", 401, riskyEmailBody, false},
		{"普通 403 不误判", 403, `{"error":{"message":"permission denied"}}`, false},
		{"普通邮箱验证提示不误判", 403, `{"error":{"message":"Please verify your email address."}}`, false},
		{"空 body 不误判", 403, "", false},
		{"未验证邮箱不误判", 403, unverifiedAccountBody, false},
		{"临时限制不误判", 403, temporaryLimitBody, false},
		{"永久黑名单不误判", 403, blacklistedBody, false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := IsRiskyEmail(testCase.statusCode, testCase.body); got != testCase.want {
				t.Fatalf("IsRiskyEmail(%d, %q) = %v, want %v", testCase.statusCode, testCase.body, got, testCase.want)
			}
		})
	}
}

// TestApplyRiskyEmailDisablesForDay 守住账号级语义：邮箱风险挡住该账号的所有模型，状态页显示
// 独立原因，并在下一个自然日重新探测，避免账号修复后一直停留在禁用状态。
func TestApplyRiskyEmailDisablesForDay(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, loc)
	s, _ := newTestStore(now)
	s.SetLocation(loc)
	s.Reconfigure(cfgWith("modelscope"))

	s.ApplyRateLimit("auth-1", "Qwen-72B", nil, 403, riskyEmailBody, now)

	for _, model := range []string{"Qwen-72B", "DeepSeek-V3"} {
		if !s.IsKeyDisabled("auth-1", model, now) {
			t.Fatalf("expected %s disabled by risky email", model)
		}
	}
	if s.IsKeyDisabled("auth-2", "Qwen-72B", now) {
		t.Fatal("risky email disable must be scoped to the owning key")
	}
	s.ApplyRateLimit("auth-english", "Qwen-72B", nil, 403, riskyEmailEnglishBody, now)
	if !s.IsKeyDisabled("auth-english", "Qwen-72B", now) {
		t.Fatal("English risky email response must disable the owning key")
	}
	view := s.Snapshot(now)["auth-1"]
	if !view.GlobalDisabled || view.GlobalReason != ReasonRiskyEmail {
		t.Fatalf("snapshot = %+v, want a daily disable with reason %q", view, ReasonRiskyEmail)
	}

	nextDay := time.Date(2026, 12, 28, 0, 5, 0, 0, loc)
	s.PruneAll(nextDay)
	if s.IsKeyDisabled("auth-1", "Qwen-72B", nextDay) {
		t.Fatal("risky email disable must be cleared at midnight")
	}
}
