package ratelimit

import (
	"fmt"
	"testing"
	"time"
)

func BenchmarkAccountRestrictionDetection(b *testing.B) {
	store, current := benchmarkStore()
	now := *current
	cases := []struct {
		name string
		run  func()
	}{
		{
			name: "TemporaryMarker",
			run: func() {
				_ = IsTemporaryLimit(403, temporaryLimitBody)
			},
		},
		{
			name: "TemporaryUntil",
			run: func() {
				_, _ = store.TemporaryLimitUntil(403, temporaryLimitBody, now)
			},
		},
		{
			name: "Blacklisted",
			run: func() {
				_ = IsBlacklisted(403, blacklistedBody)
			},
		},
		{
			name: "Ordinary403",
			run: func() {
				_ = IsTemporaryLimit(403, `{"error":{"message":"permission denied"}}`)
				_ = IsBlacklisted(403, `{"error":{"message":"permission denied"}}`)
			},
		},
	}

	for _, testCase := range cases {
		b.Run(testCase.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				testCase.run()
			}
		})
	}
}

func BenchmarkSchedulerPick(b *testing.B) {
	for _, candidateCount := range []int{10, 100, 1000} {
		b.Run(fmt.Sprintf("Candidates_%d", candidateCount), func(b *testing.B) {
			store, request := benchmarkSchedulerRequest(candidateCount)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if _, err := store.SchedulerPick(request); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkSchedulerPickSubset(b *testing.B) {
	for _, candidateCount := range []int{100, 1000} {
		b.Run(fmt.Sprintf("Configured_%d_AvailableHalf", candidateCount), func(b *testing.B) {
			store, request := benchmarkSchedulerSubsetRequest(candidateCount)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if _, err := store.SchedulerPick(request); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkResponseHandling(b *testing.B) {
	store, _ := benchmarkStore()
	responseRequest := ResponseInterceptRequest{
		Model:      "glm-5.2",
		StatusCode: 200,
		Body:       []byte(`{"id":"resp-1","object":"response","status":"completed","usage":{"input_tokens":12,"output_tokens":34}}`),
		Metadata:   map[string]any{"auth_id": "auth-1"},
	}

	b.Run("OnResponse_Completed", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			store.OnResponse(responseRequest)
		}
	})

	chunkRequest := StreamChunkInterceptRequest{
		RequestID:  "stream-1",
		Model:      "glm-5.2",
		ChunkIndex: 0,
		Body:       []byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"),
		Metadata:   map[string]any{"auth_id": "auth-1"},
	}
	b.Run("OnStreamChunk_Delta", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			store.OnStreamChunk(chunkRequest)
		}
	})
}

func BenchmarkUsageHandling(b *testing.B) {
	store, _ := benchmarkStore()
	record := UsageRecord{
		Provider: "openai-compatible-modelscope",
		AuthID:   "auth-1",
		Model:    "ZhipuAI/GLM-5.2",
		Alias:    "glm-5.2",
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		store.OnUsage(record)
	}
}

func benchmarkStore() (*Store, *time.Time) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	store, current := newTestStore(now)
	store.Reconfigure(cfgWith("modelscope"))
	store.recordSeen([]string{"auth-1"})
	return store, current
}

func benchmarkSchedulerRequest(candidateCount int) (*Store, SchedulerPickRequest) {
	store, _ := benchmarkStore()
	authIDs := make([]string, candidateCount)
	candidates := make([]Candidate, candidateCount)
	for index := range candidateCount {
		authID := fmt.Sprintf("auth-%04d", index)
		authIDs[index] = authID
		candidates[index] = Candidate{
			ID:       authID,
			Provider: "openai-compatible-modelscope",
			Priority: 1,
			Status:   "available",
		}
	}
	store.SetProviderOrderFetcher(func() map[string][]string {
		return map[string][]string{"modelscope": authIDs}
	})
	return store, SchedulerPickRequest{
		Provider:   "openai-compatible-modelscope",
		Providers:  []string{"openai-compatible-modelscope"},
		Model:      "glm-5.2",
		Candidates: candidates,
	}
}

func benchmarkSchedulerSubsetRequest(configuredCount int) (*Store, SchedulerPickRequest) {
	store, _ := benchmarkStore()
	authIDs := make([]string, configuredCount)
	candidates := make([]Candidate, 0, configuredCount/2)
	for index := range configuredCount {
		authID := fmt.Sprintf("auth-%04d", index)
		authIDs[index] = authID
		if index%2 != 0 {
			continue
		}
		candidates = append(candidates, Candidate{
			ID:       authID,
			Provider: "openai-compatible-modelscope",
			Priority: 1,
			Status:   "available",
		})
	}
	store.SetProviderOrderFetcher(func() map[string][]string {
		return map[string][]string{"modelscope": authIDs}
	})
	return store, SchedulerPickRequest{
		Provider:   "openai-compatible-modelscope",
		Providers:  []string{"openai-compatible-modelscope"},
		Model:      "glm-5.2",
		Candidates: candidates,
	}
}
