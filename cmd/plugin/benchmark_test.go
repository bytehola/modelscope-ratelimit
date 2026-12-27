package main

import (
	"fmt"
	"net/http"
	"testing"

	modelscope "modelscope-ratelimit/internal/ratelimit"
)

func BenchmarkAccountRestrictionClassification(b *testing.B) {
	cases := []struct {
		name string
		body string
	}{
		{name: "TemporaryLimit", body: temporaryLimitAccountBody},
		{name: "Blacklisted", body: blacklistedAccountBody},
		{name: "RiskyEmail", body: riskyEmailAccountBody},
		{name: "Ordinary403", body: `{"error":{"message":"permission denied"}}`},
	}
	for _, testCase := range cases {
		b.Run(testCase.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				_ = retryableResponsesFailure(http.StatusForbidden, testCase.body)
			}
		})
	}
}

func BenchmarkBuildRetrySequence(b *testing.B) {
	for _, keyCount := range []int{10, 100, 1000} {
		b.Run(fmt.Sprintf("Keys_%d", keyCount), func(b *testing.B) {
			cfg := &modelscope.Config{Providers: []string{"alpha", "beta"}}
			resolved := resolvedEntry{providerOrder: map[string][]string{
				"alpha": benchmarkAuthIDs("alpha", keyCount/2),
				"beta":  benchmarkAuthIDs("beta", keyCount-keyCount/2),
			}}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				steps := buildRetrySequence(resolved, cfg)
				if len(steps) != keyCount {
					b.Fatalf("steps = %d, want %d", len(steps), keyCount)
				}
			}
		})
	}
}

func BenchmarkHostModelExecutionRequestFor(b *testing.B) {
	request := executorRequestWithCallback{
		ExecutorRequest: pluginapiExecutorRequest("glm-5.2"),
		HostCallbackID:  "callback-1",
	}
	request.SourceFormat = "openai-response"
	request.OriginalRequest = []byte(`{"model":"glm-5.2","input":"hello"}`)
	request.Headers = http.Header{modelscope.PinnedProviderHeader: {"modelscope"}}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		_ = hostModelExecutionRequestFor(request, false)
	}
}

func benchmarkAuthIDs(provider string, count int) []string {
	ids := make([]string, count)
	for index := range count {
		ids[index] = fmt.Sprintf("%s-auth-%04d", provider, index)
	}
	return ids
}
