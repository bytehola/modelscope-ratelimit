package ratelimit

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// 最新宿主会在拦截和用量帧里携带新的关联字段。核心层必须能无损接收这些字段，
// 即使当前业务只消费其中一部分，避免升级宿主后因类型镜像过期而静默丢数据。
func TestLatestHostWireFieldsDecode(t *testing.T) {
	usagePayload, errMarshal := json.Marshal(pluginapi.UsageRecord{
		RequestID:       "request-1",
		TraceID:         "trace-1",
		SelectionID:     "selection-1",
		Provider:        "openai-compatible-modelscope",
		BaseURL:         "https://api-inference.modelscope.cn/v1",
		Model:           "ZhipuAI/GLM-5.2",
		Alias:           "glm-5.2",
		AuthID:          "auth-1",
		ReasoningEffort: "high",
		Stream:          true,
		RequestedAt:     time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC),
		Failed:          true,
		Failure: pluginapi.UsageFailure{
			StatusCode: 429,
			Body:       "insufficient balance",
		},
	})
	if errMarshal != nil {
		t.Fatalf("marshal latest usage record: %v", errMarshal)
	}

	var usage UsageRecord
	if errUnmarshal := json.Unmarshal(usagePayload, &usage); errUnmarshal != nil {
		t.Fatalf("decode latest usage record: %v", errUnmarshal)
	}
	if usage.RequestID != "request-1" || usage.TraceID != "trace-1" || usage.SelectionID != "selection-1" {
		t.Fatalf("usage correlation fields lost: %+v", usage)
	}
	if usage.BaseURL != "https://api-inference.modelscope.cn/v1" || usage.ReasoningEffort != "high" || !usage.Stream {
		t.Fatalf("latest usage fields lost: %+v", usage)
	}
	if !usage.RequestedAt.Equal(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("RequestedAt = %v", usage.RequestedAt)
	}
	if !usage.Failed || usage.Failure == nil || usage.Failure.StatusCode != 429 {
		t.Fatalf("failure fields lost: %+v", usage.Failure)
	}

	interceptPayload, errMarshal := json.Marshal(pluginapi.ResponseInterceptRequest{
		Kind:           pluginapi.ResponseInterceptKindExecution,
		RequestID:      "request-1",
		Model:          "ZhipuAI/GLM-5.2",
		RequestedModel: "glm-5.2",
		StatusCode:     429,
		Body:           []byte("insufficient balance"),
	})
	if errMarshal != nil {
		t.Fatalf("marshal latest response intercept: %v", errMarshal)
	}

	var intercept ResponseInterceptRequest
	if errUnmarshal := json.Unmarshal(interceptPayload, &intercept); errUnmarshal != nil {
		t.Fatalf("decode latest response intercept: %v", errUnmarshal)
	}
	if intercept.Kind != pluginapi.ResponseInterceptKindExecution || intercept.RequestID != "request-1" {
		t.Fatalf("response intercept correlation fields lost: %+v", intercept)
	}
}
