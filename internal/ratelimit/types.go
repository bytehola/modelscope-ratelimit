package ratelimit

import "time"

// 本文件的结构体逐字段镜像 CLIProxyAPI v8.1.29 的 sdk/pluginapi 线上格式，
// 覆盖 SchedulerPickRequest/Response、ResponseInterceptRequest/Response、
// StreamChunkInterceptRequest/Response 以及 UsageRecord/UsageFailure。
// 结构体带 json tag，SDK 胶水层可以直接序列化/反序列化。
//
// 凡是承载响应体/请求体的字段一律声明为 []byte，与宿主 pluginapi 里的同名成员保持同一
// 类型。宿主的帧是用 encoding/json 把 []byte 编码出来的，形态是 base64 字符串；声明成
// []byte 时标准库会自动解码，声明成 string 则会把 base64 密文原样收下，所有基于子串的
// 判据（response.failed、rate_limit_exceeded、insufficient_quota、审查文案）全部失效。

// SchedulerOptions 是 scheduler 请求里的 Options 子对象。
type SchedulerOptions struct {
	Headers  map[string][]string `json:"Headers,omitempty"`
	Metadata map[string]any      `json:"Metadata,omitempty"`
}

// Candidate 是宿主交给调度器的单条凭据记录。
type Candidate struct {
	ID         string            `json:"ID"`
	Provider   string            `json:"Provider"`
	Priority   int               `json:"Priority"`
	Status     string            `json:"Status"`
	Attributes map[string]string `json:"Attributes,omitempty"`
	Metadata   map[string]any    `json:"Metadata,omitempty"`
}

// SchedulerPickRequest 是 scheduler.pick 的请求载荷。
type SchedulerPickRequest struct {
	Provider   string           `json:"Provider"`
	Providers  []string         `json:"Providers,omitempty"`
	Model      string           `json:"Model"`
	Stream     bool             `json:"Stream"`
	Options    SchedulerOptions `json:"Options"`
	Candidates []Candidate      `json:"Candidates"`
}

// SchedulerPickResponse 是 scheduler.pick 的返回结果。
//
//   - Handled=true + AuthID：使用该凭据。
//   - Handled=true + DelegateBuiltin：交给指定的内置调度器
//     （"round-robin" 或 "fill-first"）。
//   - Handled=false：本次调度不由插件决定。
type SchedulerPickResponse struct {
	AuthID          string `json:"AuthID,omitempty"`
	DelegateBuiltin string `json:"DelegateBuiltin,omitempty"`
	Handled         bool   `json:"Handled"`
}

// ResponseInterceptRequest 是 response.intercept_after 的请求载荷。
type ResponseInterceptRequest struct {
	Kind            string              `json:"Kind,omitempty"`
	RequestID       string              `json:"RequestID,omitempty"`
	SourceFormat    string              `json:"SourceFormat"`
	Model           string              `json:"Model"`
	RequestedModel  string              `json:"RequestedModel"`
	Stream          bool                `json:"Stream"`
	RequestHeaders  map[string][]string `json:"RequestHeaders,omitempty"`
	ResponseHeaders map[string][]string `json:"ResponseHeaders,omitempty"`
	OriginalRequest []byte              `json:"OriginalRequest,omitempty"`
	RequestBody     []byte              `json:"RequestBody,omitempty"`
	Body            []byte              `json:"Body,omitempty"`
	StatusCode      int                 `json:"StatusCode"`
	Metadata        map[string]any      `json:"Metadata,omitempty"`
}

// ResponseInterceptResponse 是 response.intercept_after 的返回结果。
// 返回零值表示“不改动任何东西”。
type ResponseInterceptResponse struct {
	Headers      map[string][]string `json:"Headers,omitempty"`
	Body         []byte              `json:"Body,omitempty"`
	ClearHeaders []string            `json:"ClearHeaders,omitempty"`
}

// StreamChunkInterceptRequest 是 response.intercept_stream_chunk 的请求载荷。
// ChunkIndex == -1 表示仅带响应头的初始化调用。
type StreamChunkInterceptRequest struct {
	// RequestID 在最新宿主中唯一标识一条流，供插件维护跨块检测状态。
	RequestID       string              `json:"RequestID"`
	SourceFormat    string              `json:"SourceFormat"`
	Model           string              `json:"Model"`
	RequestedModel  string              `json:"RequestedModel"`
	RequestHeaders  map[string][]string `json:"RequestHeaders,omitempty"`
	ResponseHeaders map[string][]string `json:"ResponseHeaders,omitempty"`
	OriginalRequest []byte              `json:"OriginalRequest,omitempty"`
	RequestBody     []byte              `json:"RequestBody,omitempty"`
	Body            []byte              `json:"Body,omitempty"`
	HistoryChunks   [][]byte            `json:"HistoryChunks,omitempty"`
	ChunkIndex      int                 `json:"ChunkIndex"`
	Metadata        map[string]any      `json:"Metadata,omitempty"`
}

// StreamChunkInterceptResponse 是分块流拦截的返回结果。
type StreamChunkInterceptResponse struct {
	Headers      map[string][]string `json:"Headers,omitempty"`
	Body         []byte              `json:"Body,omitempty"`
	ClearHeaders []string            `json:"ClearHeaders,omitempty"`
	DropChunk    bool                `json:"DropChunk"`
}

// UsageRecord 是 usage.handle 的载荷。
type UsageRecord struct {
	RequestID            string              `json:"RequestID,omitempty"`
	TraceID              string              `json:"TraceID,omitempty"`
	SelectionID          string              `json:"SelectionID,omitempty"`
	Provider             string              `json:"Provider"`
	BaseURL              string              `json:"BaseURL,omitempty"`
	ExecutorType         string              `json:"ExecutorType"`
	Model                string              `json:"Model"`
	Alias                string              `json:"Alias,omitempty"`
	APIKey               string              `json:"APIKey,omitempty"`
	IsNativeKey          bool                `json:"IsNativeKey,omitempty"`
	AccessProvider       string              `json:"AccessProvider,omitempty"`
	SessionID            string              `json:"SessionID,omitempty"`
	ParentSessionID      string              `json:"ParentSessionID,omitempty"`
	AuthID               string              `json:"AuthID,omitempty"`
	AuthIndex            string              `json:"AuthIndex,omitempty"`
	AuthType             string              `json:"AuthType,omitempty"`
	Source               string              `json:"Source,omitempty"`
	ReasoningEffort      string              `json:"ReasoningEffort,omitempty"`
	ServiceTier          string              `json:"ServiceTier,omitempty"`
	EffectiveServiceTier string              `json:"EffectiveServiceTier,omitempty"`
	ResponseServiceTier  string              `json:"ResponseServiceTier,omitempty"`
	ResponseModel        string              `json:"ResponseModel,omitempty"`
	Generate             bool                `json:"Generate,omitempty"`
	Stream               bool                `json:"Stream,omitempty"`
	RequestedAt          time.Time           `json:"RequestedAt,omitempty"`
	Latency              time.Duration       `json:"Latency,omitempty"`
	TTFT                 time.Duration       `json:"TTFT,omitempty"`
	Failed               bool                `json:"Failed,omitempty"`
	Detail               UsageDetail         `json:"Detail,omitempty"`
	ResponseHeaders      map[string][]string `json:"ResponseHeaders,omitempty"`
	Failure              *UsageFailure       `json:"Failure,omitempty"`
}

// UsageDetail mirrors the latest host usage accounting payload. The core layer only
// consumes failure/rate-limit fields today, but keeping the full shape avoids losing
// correlation or billing fields when a newer host adds them to the same frame.
type UsageDetail struct {
	InputTokens           int64               `json:"InputTokens,omitempty"`
	OutputTokens          int64               `json:"OutputTokens,omitempty"`
	ReasoningTokens       int64               `json:"ReasoningTokens,omitempty"`
	CachedTokens          int64               `json:"CachedTokens,omitempty"`
	CacheReadTokens       int64               `json:"CacheReadTokens,omitempty"`
	CacheCreationTokens   int64               `json:"CacheCreationTokens,omitempty"`
	TotalTokens           int64               `json:"TotalTokens,omitempty"`
	CacheCreation5mTokens *int64              `json:"CacheCreation5mTokens,omitempty"`
	CacheCreation1hTokens *int64              `json:"CacheCreation1hTokens,omitempty"`
	TextInputTokens       *int64              `json:"TextInputTokens,omitempty"`
	ImageInputTokens      *int64              `json:"ImageInputTokens,omitempty"`
	AudioInputTokens      *int64              `json:"AudioInputTokens,omitempty"`
	VideoInputTokens      *int64              `json:"VideoInputTokens,omitempty"`
	FileInputTokens       *int64              `json:"FileInputTokens,omitempty"`
	CachedTextTokens      *int64              `json:"CachedTextTokens,omitempty"`
	CachedImageTokens     *int64              `json:"CachedImageTokens,omitempty"`
	CachedAudioTokens     *int64              `json:"CachedAudioTokens,omitempty"`
	TextOutputTokens      *int64              `json:"TextOutputTokens,omitempty"`
	ImageOutputTokens     *int64              `json:"ImageOutputTokens,omitempty"`
	AudioOutputTokens     *int64              `json:"AudioOutputTokens,omitempty"`
	Measurements          *[]UsageMeasurement `json:"Measurements,omitempty"`
}

// UsageMeasurement mirrors an optional upstream-metered usage value.
type UsageMeasurement struct {
	Name  string   `json:"Name"`
	Value *float64 `json:"Value,omitempty"`
	Unit  string   `json:"Unit,omitempty"`
}

// UsageFailure 描述一次失败请求。
//
// 这里的 Body 保持 string：宿主 pluginapi.UsageFailure.Body 本身就是 string，JSON 里是
// 明文而非 base64，直接用子串判据即可。
type UsageFailure struct {
	StatusCode int    `json:"StatusCode"`
	Body       string `json:"Body,omitempty"`
}
