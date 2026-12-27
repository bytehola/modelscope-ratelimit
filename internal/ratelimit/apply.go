package ratelimit

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

// ApplyRateLimit 检查 Modelscope API 的响应并记录对应的禁用状态。它是响应拦截器、
// 流拦截器（仅响应头阶段）和用量钩子共用的唯一判定入口。
//
//   - 429 + "insufficient balance" => 当日全局禁用（魔粒已耗尽）。
//   - 403 + 临时限制文案 => 禁用至文案所示日期次日 00:00。
//   - 403 + 永久黑名单 => 禁用直到插件重载。
//   - 403 + "未验证邮箱" => 当日全局禁用（账号没完成邮箱验证，魔粒不可用）。
//   - 403 + "当前绑定的邮箱存在风险" => 当日全局禁用（账号需要更换并验证新邮箱）。
func (s *Store) ApplyRateLimit(authID, model string, headers map[string][]string, statusCode int, body string, now time.Time) {
	if authID == "" {
		// 没有 auth id 就无法把禁用归因到具体凭据；用量钩子（一定带 AuthID）会补上。
		return
	}
	// 429 + "insufficient balance"（账号余额耗尽）走日禁用：这不是速率窗口，在充值之前
	// 这把 key 确实不可用。放在解析限流响应头之前判断，因为余额不足的响应可能不带限流
	// 头。该判断不受 skip_provider_on_429 影响：余额耗尽不是可恢复的速率窗口，跳过逻辑
	// 不允许绕过日禁用。
	if IsInsufficientBalance(statusCode, body) {
		s.recordSeen([]string{authID})
		s.disableGlobal(authID, model, now)
		return
	}
	// 永久黑名单比任何日禁用都更严格：命中后跨午夜、跨自然日都不会自动恢复，只能等插件重载。
	if IsBlacklisted(statusCode, body) {
		s.recordSeen([]string{authID})
		s.disableBlacklisted(authID, model, now)
		return
	}
	// 临时限制文案给出被限制到的日期。按产品语义锁到该日期次日 00:00，
	// 因而限制日当天即使只剩凌晨几个小时，也仍会覆盖整个自然日。
	if window, ok := s.TemporaryLimitWindow(statusCode, body, now); ok {
		s.recordSeen([]string{authID})
		s.DisableTemporaryLimit(authID, model, window, now)
		return
	}
	// 403 + 未验证邮箱同样是账号级事实：完成验证之前这个账号的魔粒确实不可用，它不是速率窗口。
	// 判据必须同时看状态码与文案（裸 403 另有语义）。与魔粒耗尽一样按当日禁用处理：当天完成验证
	// 后只要跨过午夜就会再试一次，不会一直卡在禁用上。
	if IsUnverifiedAccount(statusCode, body) {
		s.recordSeen([]string{authID})
		s.disableGlobalWithReason(authID, model, ReasonUnverified, now)
		return
	}
	// 403 + 绑定邮箱风险同样是账号级条件：服务端要求更换并验证新邮箱，换 key 或换模型都无法恢复。
	// 与未验证邮箱一样按当日禁用处理，避免账号修好后永久停留在插件状态里。
	if IsRiskyEmail(statusCode, body) {
		s.recordSeen([]string{authID})
		s.disableGlobalWithReason(authID, model, ReasonRiskyEmail, now)
		return
	}
}

// IsResponsesRateLimitExceeded 判断一个 Responses API 事件是不是速率/额度被拒（即
// response.failed + rate_limit_exceeded）。匹配的是带引号的 JSON 取值 token
// （"response.failed" / "rate_limit_exceeded"），因此能容忍冒号后的空格和 SSE 的 "data:"
// 分帧。
//
// 它只说明“这一次请求被拒”，不说明整家共享额度耗尽：实测中 Modelscope 在单把 key 魔粒耗尽或
// 撞上该 key 的速率窗口时都会回这个事件（同一个账号条件在 Chat 侧表现为 429 + "insufficient
// balance"），换同一家的下一把 key 通常立刻能服务。因此它只允许触发逐 key 处理；要摘掉整个
// provider 必须另外命中 IsPoolLevelQuotaExhausted。
func IsResponsesRateLimitExceeded(body string) bool {
	if body == "" {
		return false
	}
	return strings.Contains(body, `"response.failed"`) &&
		strings.Contains(body, `"rate_limit_exceeded"`)
}

// IsResponsesFailed 判断一个 Responses API 事件是否是任意一种 response.failed（不限于
// rate_limit_exceeded）。Responses 协议会把错误以 HTTP 200 的 SSE + response.failed 事
// 件送回来，所以执行器必须识别出所有这类情况并换下一把 key/下一个 provider 重试，而不
// 是把 200 当成真正成功。与 IsResponsesRateLimitExceeded 一样，这里匹配带引号的
// token，避免因为 JSON 空格或 SSE 分帧而漏判。
func IsResponsesFailed(body string) bool {
	if body == "" {
		return false
	}
	return strings.Contains(body, `"response.failed"`)
}

// inputInspectionMarkers 是上游"输入内容审查未通过"的错误特征（大小写不敏感子串）。
// Modelscope 背后的算法侧拦下请求内容时回 DataInspectionFailed，文案形如
// "<400> InternalError.Algo.DataInspectionFailed: Input text data may contain
// inappropriate content."。Responses 协议把它塞进 HTTP 200 + response.failed，而且
// error.code 被降级成 server_error，所以只能靠 code 与 message 里的特征串识别。
var inputInspectionMarkers = []string{
	"datainspectionfailed",
	"data_inspection_failed",
	"inappropriate content",
}

// outputInspectionMarker 标记"被拦下的是模型输出"而不是输入。这类失败不完全是请求侧的
// 问题：换一把 key 重新生成有可能过审，所以仍按常规轮换处理，不直接报错给客户端。
const outputInspectionMarker = "output text data"

// IsInputContentInspectionFailed 判断一次失败响应是不是"客户端请求的内容被上游审查拦下"。
//
// 命中即代表换 key、换 provider 都救不回来：同一个请求体在任何一把凭据上都会撞上同一条
// 审查规则，逐 key 轮换只是把同一个非法请求往上游重复投递，所以调用方必须把错误直接回给
// 客户端（与 Chat 侧上游直接回 400 时的表现一致）。
//
// 只允许在"这次请求已经失败"的分支上调用（response.failed，或 200 + 裸错误文档）：判据是
// 子串匹配，正常完成的响应里若模型自己生成了这些字样会被误判。
func IsInputContentInspectionFailed(body string) bool {
	if body == "" {
		return false
	}
	lower := strings.ToLower(body)
	matched := false
	for _, marker := range inputInspectionMarkers {
		if strings.Contains(lower, marker) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	return !strings.Contains(lower, outputInspectionMarker)
}

// responsesFailureMessageProbe 从失败响应里取上游的错误文案。字段布局同时覆盖 Responses
// 事件（{"response":{"error":{"message":...}}}）、Modelscope 以 200 回送的裸错误文档
// （{"code":...,"message":...}），以及 OpenAI 风格的 {"error":{"message":...}}。
type responsesFailureMessageProbe struct {
	Message *string `json:"message"`
	Error   *struct {
		Message *string `json:"message"`
	} `json:"error"`
	Response *struct {
		Error *struct {
			Message *string `json:"message"`
		} `json:"error"`
	} `json:"response"`
}

// ResponsesFailureMessage 从一段已经判定为失败的响应里取出上游给客户端看的错误文案。
// SSE 的 "data:" 分帧、裸 JSON 错误文档、以及 {"response":{...}} 包装都覆盖；取不到
// message 时返回空串，由调用方决定回退成什么（例如响应体摘要）。
func ResponsesFailureMessage(body string) string {
	raw := strings.TrimSpace(body)
	if raw == "" {
		return ""
	}
	// SSE 帧可能带 event:/id: 等行，只取第一条 data: 之后的 JSON。
	if idx := firstSSEDataFieldIndex(raw); idx >= 0 {
		line := raw[idx:]
		if end := strings.IndexByte(line, '\n'); end >= 0 {
			line = line[:end]
		}
		raw = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	}
	if !strings.HasPrefix(raw, "{") {
		return ""
	}
	var probe responsesFailureMessageProbe
	if err := json.Unmarshal([]byte(raw), &probe); err != nil {
		return ""
	}
	candidates := []*string{probe.Message}
	if probe.Error != nil {
		candidates = append(candidates, probe.Error.Message)
	}
	if probe.Response != nil && probe.Response.Error != nil {
		candidates = append(candidates, probe.Response.Error.Message)
	}
	for _, candidate := range candidates {
		if candidate != nil && strings.TrimSpace(*candidate) != "" {
			return strings.TrimSpace(*candidate)
		}
	}
	return ""
}

// responsesErrorProbe 只读取顶层 JSON 文档中足够的信息，用来把上游错误体与合法的
// Responses 载荷区分开。只看顶层成员，所以工具调用或消息内容里嵌套的
// "code"/"message" 字段不会造成误判。
type responsesErrorProbe struct {
	Object  *string          `json:"object"`
	Error   *json.RawMessage `json:"error"`
	Code    *string          `json:"code"`
	Message *string          `json:"message"`
}

// IsResponsesErrorPayload 判断一个以 HTTP 200 返回的响应体实际上是不是错误文档而不是
// Response 资源。Modelscope 会把部分拒绝（参数非法、模型不支持）以 200 + 裸
// {"code":...,"message":...} 返回；而 Responses 协议本身在 completed 的对象里会保留
// "error":null。所以无论是对 "error" 做子串匹配还是只看状态码都不足以下结论，调用方借
// 此避免把上游失败当成成功响应交给客户端。
func IsResponsesErrorPayload(body string) bool {
	body = strings.TrimSpace(body)
	if !strings.HasPrefix(body, "{") {
		return false
	}
	// 解码前的廉价预筛：真实响应体很大，只要通篇没有提到 error 或 code，就不可能是错误
	// 文档。
	if !strings.Contains(body, `"error"`) && !strings.Contains(body, `"code"`) {
		return false
	}
	var probe responsesErrorProbe
	if err := json.Unmarshal([]byte(body), &probe); err != nil {
		return false
	}
	if hasJSONErrorValue(probe.Error) {
		return true
	}
	if probe.Object != nil && strings.EqualFold(strings.TrimSpace(*probe.Object), "response") {
		// error 为 null/空的 Response 资源是真正的成功。
		return false
	}
	return probe.Code != nil && strings.TrimSpace(*probe.Code) != "" &&
		probe.Message != nil && strings.TrimSpace(*probe.Message) != ""
}

// hasJSONErrorValue 判断 "error" 成员是否真的带了内容。null、空对象/空数组、空字符串
// 都表示“没有错误”。
func hasJSONErrorValue(raw *json.RawMessage) bool {
	if raw == nil {
		return false
	}
	switch strings.TrimSpace(string(*raw)) {
	case "", "null", "{}", "[]", `""`:
		return false
	default:
		return true
	}
}

// ResponsesFirstDataEvent 返回到“第一个带 data 字段的完整 SSE 事件”结束处的字节。在字
// 段本身和事件分发边界都到达之前返回 false；atEOF 为真时例外（SSE 允许最后一个事件由
// 流结束来触发）。
func ResponsesFirstDataEvent(body string, atEOF bool) (string, bool) {
	dataStart := firstSSEDataFieldIndex(body)
	if dataStart < 0 {
		return "", false
	}

	for i := dataStart; i < len(body); i++ {
		if body[i] != '\n' {
			continue
		}
		if i+1 < len(body) && body[i+1] == '\n' {
			return body[:i+1], true
		}
		if i+2 < len(body) && body[i+1] == '\r' && body[i+2] == '\n' {
			return body[:i+1], true
		}
	}

	if atEOF {
		return body, true
	}
	return "", false
}

func firstSSEDataFieldIndex(body string) int {
	for start := 0; start < len(body); {
		relEnd := strings.IndexByte(body[start:], '\n')
		end := len(body)
		hasNewline := relEnd >= 0
		if hasNewline {
			end = start + relEnd
		}

		line := strings.TrimSuffix(body[start:end], "\r")
		if strings.HasPrefix(line, "data:") {
			return start
		}
		if !hasNewline {
			break
		}
		start = end + 1
	}
	return -1
}

// IsPoolLevelQuotaExhausted 判断响应体是否代表“整家共享额度耗尽”：只有带引号的
// "insufficient_quota" token 才算，Chat 的 429 JSON 与 Responses 的 200 SSE 事件都用它表
// 达。这是 skip_provider_on_429 唯一允许把整个 provider 放进 skip 集的依据；
// response.failed + rate_limit_exceeded 不在其列，那只代表这一把 key。
//
// 判定用子串匹配（带引号，避免命中普通文案），因为这条判断在每次失败响应的热路径上。
func IsPoolLevelQuotaExhausted(body string) bool {
	return strings.Contains(body, `"insufficient_quota"`)
}

// isInsufficientQuota 判断一次失败响应是否值得为该 key 施加 insufficient_quota 冷却：既包
// 括池级的 429 + "insufficient_quota"，也包括 Responses API 以 200 流事件回送的速率拒绝。
// 冷却只影响这一把 key（外加全局退避档位），所以这里可以放宽；要摘掉整个 provider 必须再用
// IsPoolLevelQuotaExhausted 判一次。
func isInsufficientQuota(statusCode int, body string) bool {
	if IsResponsesRateLimitExceeded(body) {
		return true
	}
	return statusCode == 429 && IsPoolLevelQuotaExhausted(body)
}

// IsInsufficientBalance 判断响应是否是 body 里带 "insufficient balance" 字样的 429
// （账号余额耗尽）。与 insufficient_quota（整家共享的额度耗尽）不同，余额耗尽意味着在充值之
// 前这把 key 真的不可用，因此不论 skip_provider_on_429 如何都会触发日禁用。判定用对
// "insufficient balance"（中间是空格而非下划线）的大小写不敏感子串匹配，以覆盖各种
// JSON 写法。
func IsInsufficientBalance(statusCode int, body string) bool {
	if statusCode != 429 {
		return false
	}
	return strings.Contains(strings.ToLower(body), "insufficient balance")
}

const temporaryLimitMarker = "魔粒限制使用至"

var temporaryLimitPattern = regexp.MustCompile(`魔粒限制使用至\s*(\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2})`)

// IsTemporaryLimit 判断一次失败是否是 403 + Modelscope 临时限制文案。具体解除时间由
// Store.TemporaryLimitUntil 按插件配置时区解析。
func IsTemporaryLimit(statusCode int, body string) bool {
	return statusCode == 403 && strings.Contains(body, temporaryLimitMarker)
}

// TemporaryLimitWindow 同时保留服务端文案时间与实际调度解除时间。页面展示前者；调度器使用后者。
type TemporaryLimitWindow struct {
	ReportedUntil time.Time
	ReleaseUntil  time.Time
}

// TemporaryLimitUntil 返回临时限制在调度器中的实际解除时刻。
func (s *Store) TemporaryLimitUntil(statusCode int, body string, now time.Time) (time.Time, bool) {
	window, ok := s.TemporaryLimitWindow(statusCode, body, now)
	return window.ReleaseUntil, ok
}

// TemporaryLimitWindow 解析“魔粒限制使用至 YYYY-MM-DD HH:MM”。ReportedUntil 保留服务器文案
// 时间；ReleaseUntil 按业务规则取限制日次日 00:00。文案带标记但日期无法解析时，只保守禁用当前
// 自然日剩余时间，避免继续轮换同一账号。
func (s *Store) TemporaryLimitWindow(statusCode int, body string, now time.Time) (TemporaryLimitWindow, bool) {
	if !IsTemporaryLimit(statusCode, body) {
		return TemporaryLimitWindow{}, false
	}
	loc := s.location()
	window := TemporaryLimitWindow{ReleaseUntil: nextMidnight(now, loc)}
	match := temporaryLimitPattern.FindStringSubmatch(body)
	if len(match) != 2 {
		return window, true
	}
	reportedUntil, err := time.ParseInLocation("2006-01-02 15:04", strings.Join(strings.Fields(match[1]), " "), loc)
	if err != nil {
		return window, true
	}
	window.ReportedUntil = reportedUntil
	year, month, day := reportedUntil.Date()
	releaseUntil := time.Date(year, month, day+1, 0, 0, 0, 0, loc)
	if releaseUntil.After(now) {
		window.ReleaseUntil = releaseUntil
	}
	return window, true
}

// IsBlacklisted 判断一次失败是否是 403 + "账号因可疑活动被永久拉黑"。
// 必须同时命中 blacklisted 与 suspicious activities，避免把普通内容黑名单文案当成账号封禁。
func IsBlacklisted(statusCode int, body string) bool {
	if statusCode != 403 || body == "" {
		return false
	}
	lower := strings.ToLower(body)
	return strings.Contains(lower, "blacklisted") && strings.Contains(lower, "suspicious activities")
}

// unverifiedAccountMarkers 是上游"账号未完成邮箱验证"的 403 文案特征（大小写不敏感子串）。
// 实测文案形如 "For account security, please complete your profile via email verification.
// ModelScope Magicubes is only available to verified accounts. Please refer to
// https://modelscope.cn/my/settings/account"，并附带一个 request_id；判据不得依赖 request_id。
var unverifiedAccountMarkers = []string{
	"email verification",
	"verified accounts",
	"/my/settings/account",
}

// IsUnverifiedAccount 判断一次失败是不是 403 + "未验证邮箱"：账号没完成邮箱验证时，魔粒推理接口
// 直接拒绝服务，充魔粒也救不回来，唯一出路是在账号设置页完成验证。
//
// 必须同时看状态码与文案：403 还有别的权限语义，只看状态码会把无关失败误判成账号未验证。命中的
// 凭据当天全局禁用（与魔粒耗尽共用日禁用路径），因为这是账号级条件，与用哪把 key、请求哪个模型
// 都无关。
func IsUnverifiedAccount(statusCode int, body string) bool {
	if statusCode != 403 || body == "" {
		return false
	}
	lower := strings.ToLower(body)
	for _, marker := range unverifiedAccountMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// riskyEmailMarkers 是上游"当前绑定邮箱存在风险"的中英文 403 文案特征。服务端要求更换并验证
// 新邮箱，在账号侧修复之前该账号无法使用魔粒；判据不依赖 request_id，也不把普通 403 当成邮箱问题。
var riskyEmailMarkers = []string{
	"当前绑定的邮箱存在风险",
	"更换并验证新邮箱",
	"email address linked to your account was flagged as a security risk",
	"verify the new address",
}

// IsRiskyEmail 判断一次失败是不是 403 + 绑定邮箱风险。它与未验证邮箱同属账号级、可修复的
// 邮件配置问题，因此由调度器按当日禁用处理；用户完成邮箱更换和验证后，下一次跨日探测会恢复。
func IsRiskyEmail(statusCode int, body string) bool {
	if statusCode != 403 || body == "" {
		return false
	}
	lower := strings.ToLower(body)
	for _, marker := range riskyEmailMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// IsModelNotReady 判断响应是否是 503 + `model_not_ready`：这一家此刻服务不了这个模型
// （上游 vLLM 还在加载权重，实测文案是 "模型尚未就绪：🟠 8卡加载中"）。它与 405 同类，是
// provider/模型层面的可用性事实，与用哪把 key 无关：本家所有 key 都会以同样的方式被拒，逐 key
// 轮换只是白撞（线上一次请求撞掉数百把 key、每把 ~700ms）。摘家与 405 共用 skip_provider_on_429
// 这道闸门。
//
// 状态码必须是 503，不做 5xx 放宽：502/504 多数出在网关与链路上，换一把 key、换一个账号就可能
// 正常，把它们一起摘家会误伤一家好凭据。判据本身用带引号的 "model_not_ready" token，与
// IsPoolLevelQuotaExhausted 同风格，能容忍 JSON 空格与 SSE 分帧。
func IsModelNotReady(statusCode int, body string) bool {
	if statusCode != 503 {
		return false
	}
	return strings.Contains(body, `"model_not_ready"`)
}

// IsProviderAvailabilityRejection 判断一次失败是不是"这一家（而不是这一把 key）服务不了当前
// 请求"：405 表示这家不接受当前端点/协议，503 + model_not_ready 表示模型还没加载好。两者都与
// 凭据无关，本家所有 key 都会以同样的方式被拒，所以调用方应当摘掉这一家而不是逐 key 白撞。
//
// 池级 insufficient_quota 刻意不在其列：那是共享额度耗尽，由 IsPoolLevelQuotaExhausted 单独
// 判定，语义与恢复方式都不同。
func IsProviderAvailabilityRejection(statusCode int, body string) bool {
	return statusCode == 405 || IsModelNotReady(statusCode, body)
}

// ApplyInsufficientQuotaCooldown 检查一次额度/速率失败（判据 isInsufficientQuota：Chat 的
// 429 + insufficient_quota，或 Responses 以 HTTP 200 回送的 rate_limit_exceeded），命中后给
// 该 key 设一个短期冷却。
//
// 冷却的实际效果不是“换一把 key”，而是让 SchedulerPick 在窗口内阻塞全部托管挑选：Modelscope
// 的额度在所有托管 key 与托管 provider 之间共享，逐个换 key 只会把上游 429 撞一遍。与日禁用
// 不同，冷却到期后 key 自动重新可用，不必等到午夜。cfg.InsufficientQuotaCooldown <= 0 时整个
// 函数是空操作（不做冷却，失败立刻轮换下一把 key / 下一家）。
func (s *Store) ApplyInsufficientQuotaCooldown(authID, model string, statusCode int, body string, now time.Time) {
	if authID == "" {
		return
	}
	cfg := s.config()
	if cfg.InsufficientQuotaCooldown <= 0 {
		return
	}
	if !isInsufficientQuota(statusCode, body) {
		return
	}
	s.recordSeen([]string{authID})
	s.setCooldown(authID, cfg.InsufficientQuotaCooldown, now)
}

// OnResponse 处理 response.intercept_after：解析响应头并更新状态，返回一个不改动任何
// 东西的拦截结果（本插件只观察，绝不改写 Modelscope 的响应）。
func (s *Store) OnResponse(req ResponseInterceptRequest) ResponseInterceptResponse {
	authID := AuthIDFromMetadata(req.Metadata)
	body := string(req.Body)
	s.ApplyRateLimit(authID, req.Model, req.ResponseHeaders, req.StatusCode, body, s.now())
	if IsResponsesRateLimitExceeded(body) {
		if s.consumeResponsesRateLimitApplied(authID, s.now()) {
			return ResponseInterceptResponse{}
		}
		s.ApplyResponsesRateLimit(
			authID,
			ProviderFromMetadata(req.Metadata),
			req.RequestedModel,
			body,
			s.now(),
		)
	}
	return ResponseInterceptResponse{}
}

const (
	// responsesRateLimitTailBytes 只用于没有 RequestID 的旧宿主 HistoryChunks 窗口。
	responsesRateLimitTailBytes        = 64 << 10
	responsesRateLimitStreamTTL        = 10 * time.Minute
	responsesRateLimitStreamPruneEvery = time.Minute
)

// responsesRateLimitHistoryWindow 为旧宿主构造判据窗口。旧协议仍发送 HistoryChunks，
// 可以从中取有限尾部；schema 5+ 的新宿主走插件自维护的 streamDetection。
func responsesRateLimitHistoryWindow(history [][]byte, body []byte) string {
	if len(history) == 0 {
		return string(body)
	}
	parts := make([][]byte, 0, len(history)+1)
	remaining := responsesRateLimitTailBytes
	for i := len(history) - 1; i >= 0 && remaining > 0; i-- {
		chunk := history[i]
		if len(chunk) > remaining {
			chunk = chunk[len(chunk)-remaining:]
		}
		parts = append(parts, chunk)
		remaining -= len(chunk)
	}
	var window strings.Builder
	for i := len(parts) - 1; i >= 0; i-- {
		window.Write(parts[i])
	}
	window.Write(body)
	return window.String()
}

func (s *Store) resetStreamDetection(requestID string) {
	if requestID == "" {
		return
	}
	s.streamDetectionMu.Lock()
	delete(s.streamDetections, requestID)
	s.streamDetectionMu.Unlock()
}

func (s *Store) resetAllStreamDetections() {
	s.streamDetectionMu.Lock()
	s.streamDetections = make(map[string]streamDetectionState)
	s.streamDetectionLastPrune = time.Time{}
	s.streamDetectionMu.Unlock()
}

func (s *Store) pruneStreamDetectionsLocked(now time.Time) {
	if !s.streamDetectionLastPrune.IsZero() &&
		now.Sub(s.streamDetectionLastPrune) < responsesRateLimitStreamPruneEvery {
		return
	}
	s.streamDetectionLastPrune = now
	for requestID, state := range s.streamDetections {
		if now.Sub(state.updatedAt) > responsesRateLimitStreamTTL {
			delete(s.streamDetections, requestID)
		}
	}
}

func (s *Store) pruneStreamDetections(now time.Time) {
	s.streamDetectionMu.Lock()
	s.pruneStreamDetectionsLocked(now)
	s.streamDetectionMu.Unlock()
}

var (
	responseFailedToken         = []byte(`"response.failed"`)
	rateLimitExceededToken      = []byte(`"rate_limit_exceeded"`)
	insufficientQuotaToken      = []byte(`"insufficient_quota"`)
	streamDetectionOverlap      = len(rateLimitExceededToken) - 1
	responsesStreamBoundaryCRLF = []byte("\r\n\r\n")
)

type responsesRateLimitDetection struct {
	rateLimited    bool
	poolLevelQuota bool
}

// responsesRateLimitDetection 增量扫描本次流块。新宿主通过 RequestID 标识同一个流，插件只保留
// 足够覆盖跨块标记的尾部和小型事件状态，不再为每个分块重建并全量扫描 64 KiB 历史窗口。
// 旧宿主没有 RequestID 时继续使用宿主提供的 HistoryChunks。
func (s *Store) responsesRateLimitDetection(req StreamChunkInterceptRequest) responsesRateLimitDetection {
	if req.RequestID == "" {
		body := responsesRateLimitHistoryWindow(req.HistoryChunks, req.Body)
		return responsesRateLimitDetection{
			rateLimited:    IsResponsesRateLimitExceeded(body),
			poolLevelQuota: IsPoolLevelQuotaExhausted(body),
		}
	}

	now := s.now()
	s.streamDetectionMu.Lock()
	defer s.streamDetectionMu.Unlock()
	if s.streamDetections == nil {
		s.streamDetections = make(map[string]streamDetectionState)
	}
	s.pruneStreamDetectionsLocked(now)

	state := s.streamDetections[req.RequestID]
	detection := scanResponsesStreamChunk(&state, req.Body, now)
	if len(state.markerTail) == 0 && !state.responseFailed && !state.rateLimitExceeded && !state.poolLevelQuota {
		delete(s.streamDetections, req.RequestID)
	} else {
		s.streamDetections[req.RequestID] = state
	}
	return detection
}

func scanResponsesStreamChunk(state *streamDetectionState, chunk []byte, now time.Time) responsesRateLimitDetection {
	data := make([]byte, 0, len(state.markerTail)+len(chunk))
	data = append(data, state.markerTail...)
	data = append(data, chunk...)
	state.markerTail = nil

	var detection responsesRateLimitDetection
	cursor := 0
	for {
		boundaryStart, boundaryEnd := nextResponsesStreamBoundary(data, cursor)
		if boundaryStart < 0 {
			break
		}
		updateResponsesStreamMarkers(state, data[cursor:boundaryEnd])
		detection.merge(evaluateResponsesStreamEvent(state))
		*state = streamDetectionState{updatedAt: now}
		cursor = boundaryEnd
	}

	if cursor < len(data) {
		updateResponsesStreamMarkers(state, data[cursor:])
		detection.merge(evaluateResponsesStreamEvent(state))
		state.markerTail = copyMarkerTail(data[cursor:])
	}
	state.updatedAt = now
	return detection
}

func nextResponsesStreamBoundary(data []byte, start int) (int, int) {
	for index := start; index < len(data); index++ {
		if data[index] == '\n' && index+1 < len(data) && data[index+1] == '\n' {
			return index, index + 2
		}
		if data[index] == '\r' && index+len(responsesStreamBoundaryCRLF) <= len(data) &&
			bytes.Equal(data[index:index+len(responsesStreamBoundaryCRLF)], responsesStreamBoundaryCRLF) {
			return index, index + len(responsesStreamBoundaryCRLF)
		}
	}
	return -1, -1
}

func updateResponsesStreamMarkers(state *streamDetectionState, event []byte) {
	state.responseFailed = state.responseFailed || bytes.Contains(event, responseFailedToken)
	state.rateLimitExceeded = state.rateLimitExceeded || bytes.Contains(event, rateLimitExceededToken)
	state.poolLevelQuota = state.poolLevelQuota || bytes.Contains(event, insufficientQuotaToken)
}

func evaluateResponsesStreamEvent(state *streamDetectionState) responsesRateLimitDetection {
	if state.rateLimitApplied || !state.responseFailed || !state.rateLimitExceeded {
		return responsesRateLimitDetection{}
	}
	state.rateLimitApplied = true
	return responsesRateLimitDetection{rateLimited: true, poolLevelQuota: state.poolLevelQuota}
}

func copyMarkerTail(event []byte) []byte {
	if len(event) > streamDetectionOverlap {
		event = event[len(event)-streamDetectionOverlap:]
	}
	return append([]byte(nil), event...)
}

func (d *responsesRateLimitDetection) merge(other responsesRateLimitDetection) {
	d.rateLimited = d.rateLimited || other.rateLimited
	d.poolLevelQuota = d.poolLevelQuota || other.poolLevelQuota
}

// OnStreamChunk 处理 response.intercept_stream_chunk。只有仅带头信息的初始化调用
// （ChunkIndex == -1）才带限流响应头，数据块原样放行。
func (s *Store) OnStreamChunk(req StreamChunkInterceptRequest) StreamChunkInterceptResponse {
	if req.ChunkIndex == -1 {
		s.resetStreamDetection(req.RequestID)
		authID := AuthIDFromMetadata(req.Metadata)
		s.ApplyRateLimit(authID, req.Model, req.ResponseHeaders, 0, "", s.now())
		return StreamChunkInterceptResponse{}
	}
	detection := s.responsesRateLimitDetection(req)
	if detection.rateLimited {
		authID := AuthIDFromMetadata(req.Metadata)
		if s.consumeResponsesRateLimitApplied(authID, s.now()) {
			return StreamChunkInterceptResponse{}
		}
		s.applyResponsesRateLimit(
			authID,
			ProviderFromMetadata(req.Metadata),
			req.RequestedModel,
			detection.poolLevelQuota,
			s.now(),
		)
	}
	return StreamChunkInterceptResponse{}
}

// ApplyResponsesRateLimit 处理如今以 HTTP 200 + response.failed 形态出现的 Responses API
// 额度/速率失败。
//
// 只有 body 里带池级 "insufficient_quota" 时，skip_provider_on_429 才有资格把整家摘掉。其余
// 情况（最常见的是该 key 自己的速率窗口/魔粒耗尽）一律按逐 key 冷却处理，本家剩下的 key 继续
// 轮换：一次 key 级失败就换 provider 会在第一家还剩大量可用凭据时，把请求交给另一家的另一个上
// 游模型。
func (s *Store) ApplyResponsesRateLimit(authID, provider, model, body string, now time.Time) {
	s.applyResponsesRateLimit(authID, provider, model, IsPoolLevelQuotaExhausted(body), now)
}

func (s *Store) applyResponsesRateLimit(authID, provider, model string, poolLevelQuota bool, now time.Time) {
	if authID == "" {
		return
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	cfg := s.config()
	s.recordSeen([]string{authID})
	s.recordRateLimit()
	if cfg.SkipProviderOn429 && poolLevelQuota {
		// 池级额度耗尽：整家进 skip 集，latch 到任意一次 200 为止。
		if provider != "" {
			s.SetSkipProvider(extractProviderName(provider))
		}
	} else {
		// key 级速率窗口（或跳过模式关闭）：只冷却这一把 key，本家剩下的 key 继续轮换。
		if cfg.InsufficientQuotaCooldown > 0 {
			s.setCooldown(authID, cfg.InsufficientQuotaCooldown, now)
		}
	}
	// 两个标记无条件落账：这类失败以 HTTP 200 送达，否则随后的用量钩子会把它当成健康响应，
	// 把刚设好的 skip 与退避清掉。
	s.markResponsesRateLimited(authID, now)
	s.markResponsesRateLimitApplied(authID, now)
}

// OnUsage 处理 usage.handle。UsageRecord 同时带有 AuthID、Model 和响应头，因此这里是
// 权威的关联入口（流式与非流式都覆盖）。
//
// 模型名对齐：CLIProxyAPI 的调度器（SchedulerPick）收到的是*客户端请求的别名*（例如
// "glm-5.2"），不是解析后的上游模型名；而用量记录里 rec.Model 是解析后的上游模型（例
// 如 "ZhipuAI/GLM-5.2"），rec.Alias 才是请求的别名。由于 429 走的是执行器的错误路径
// （宿主提前返回，不会调用响应拦截器），本钩子是记录限流响应对应禁用的唯一路径，而它
// 过去按上游名做键。调度器随后用别名去查 isDisabled，什么都查不到 —— 一旦宿主自己的短
// 冷却过期而本插件的日禁用仍在，就会把请求重新派给已耗尽的 key，继续吃上游 429。现在
// 禁用按调度器检查的那个名字（别名）做键，isDisabled(id, alias) 就能命中；没有配置别名
// 时（别名 == 上游名）回退到 rec.Model。
func (s *Store) OnUsage(rec UsageRecord) {
	// 先记录 别名 -> 上游名 的映射，这样下面通过 ApplyRateLimit 打出的禁用日志能显示上
	// 游名。
	s.recordAlias(rec.Alias, rec.Model)
	model := strings.TrimSpace(rec.Alias)
	if model == "" {
		model = rec.Model
	}
	now := s.now()
	// 提取状态码和 body，让 ApplyRateLimit 能识别 "insufficient balance"（魔粒耗尽），
	// 并把该 key 当天全局禁用。
	var statusCode int
	var body string
	if rec.Failed && rec.Failure != nil {
		statusCode = rec.Failure.StatusCode
		body = rec.Failure.Body
	}
	s.ApplyRateLimit(rec.AuthID, model, rec.ResponseHeaders, statusCode, body, now)
	cfg := s.config()
	// 托管 provider 返回成功（非失败）响应，说明共享的上游额度已恢复：重置指数退避，让
	// 下一次 insufficient_quota 失败重新从配置的基准值开始。只有托管 provider 才触发重
	// 置 —— 非托管兜底（例如阿里）返回的 200 不应该重置一个无关的、已耗尽的托管 provider
	// 的退避。这件事不放在 ApplyRateLimit 里做，因为 429+insufficient_quota 的响应可能带
	// 着 remaining > 0 的限流头（那是单请求速率限制，不是计费额度耗尽），否则每次失败都
	// 会错误地重置退避。
	if !rec.Failed && cfg.ManagesProvider(rec.Provider) {
		// Responses API 的额度失败以 HTTP 200 到达，用量钩子否则会把它误读成健康响应，
		// 把 applyResponsesRateLimit 刚设置的退避/跳过状态清掉。
		if s.consumeResponsesRateLimited(rec.AuthID, now) {
			return
		}
		s.resetCooldownBackoff()
		s.recordSuccess(rec.AuthID)
		s.recordModelUsage(s.displayName(model))
	}
	// 任意 200（无论托管还是非托管）都清空按 provider 的 skip 集，让下一次请求重新去试
	// 免费的托管额度。这就是“优先用免费额度”策略：每个新请求先试托管，只有
	// 429+insufficient_quota 之后才跳到非托管兜底。同时把跨家游标复位到 0（当前实现里
	// 没有任何路径会推进它，因此调度恒定从第一个 provider 开始）；真正跨请求轮转的只有
	// 各家的 key 游标。
	if !rec.Failed {
		s.ClearAllSkippedProviders()
		s.ClearSkipRoundDone()
		s.resetManagedProviderCursor()
	}

	// 429 走的是执行器的错误路径（宿主提前返回，不会调用响应拦截器），所以 OnUsage 是
	// 识别 429 的权威路径。用量钩子对*每一个* provider 都会触发（宿主的用量管理器把每条
	// 记录无条件分发给所有插件），因此同样返回 429+insufficient_quota 的非托管兜底
	// provider（例如阿里百炼）绝不能被施加冷却。用 ManagesProvider 做守卫，只影响被监控
	// 的 provider。
	if rec.Failed && rec.Failure != nil {
		if cfg.ManagesProvider(rec.Provider) {
			// 记录托管 provider 的 429（状态页的当日计数）。
			if rec.Failure.StatusCode == 429 {
				s.recordRateLimit()
			}
			// 401 Unauthorized：api key 无效或已过期。把该凭据全局禁用直到插件重启（午夜
			// 不恢复），这样调度器会跳过它。状态页显示“密钥失效”。
			if rec.Failure.StatusCode == 401 {
				s.recordSeen([]string{rec.AuthID})
				s.disableUnauthorized(rec.AuthID, now)
				return
			}
			// skip_provider_on_429 模式：两类失败会把整家放进 skip 集，后续 SchedulerPick
			// 就会过滤掉它的候选。
			//   - 池级 insufficient_quota（Chat 的 429 JSON，或 Responses 以 200 + SSE
			//     response.failed 回送的同一种 code）：共享额度耗尽。
			//   - 本家不能服务当前请求（IsProviderAvailabilityRejection）：405 是端点/协议不
			//     被接受，503 + model_not_ready 是模型还在加载。
			// 只摘真正命中这两类判据的那一家，其他托管 provider 仍然可用。latch 语义：条目会跨
			// 非托管失败保留，由任意 200（OnUsage）或“托管候选已全部试过”来清空——对
			// model_not_ready 这种暂时性状态正好等于"下一次成功之后再探测一遍"。其他类型的 429
			// （exceeded-today、limit_burst_rate）走常规的日禁用 + 冷却处理。
			//
			// 池级判据用 IsPoolLevelQuotaExhausted，不是宽口径的 isInsufficientQuota：后者会
			// 把 Responses 的 key 级 rate_limit_exceeded（以 HTTP 200 回送，因此也会走到这条
			// 用量记录）算进来，那只会把整家误摘掉。405 与 body 无关；model_not_ready 反过来
			// 必须看 body，5xx 本身太宽。
			if cfg.SkipProviderOn429 && (IsProviderAvailabilityRejection(statusCode, body) || IsPoolLevelQuotaExhausted(body)) {
				s.recordSeen([]string{rec.AuthID})
				providerName := extractProviderName(rec.Provider)
				s.SetSkipProvider(providerName)
				s.log.Printf("modelscope-ratelimit: managed %d, skip provider %s model=%s", statusCode, providerName, s.displayName(model))
			}
			// 冷却兜底：仅在跳过模式关闭时执行（该模式下 429 由 skip 集处理，不用冷却）。
			// SchedulerPick 里的冷却阻塞段在跳过模式开启时同样会被绕过。
			if !cfg.SkipProviderOn429 {
				s.ApplyInsufficientQuotaCooldown(rec.AuthID, model, rec.Failure.StatusCode, rec.Failure.Body, now)
			}
		}
	}
}

// authIDKeys 是把一次响应/流拦截调用关联回具体凭据时，按优先级依次尝试的 metadata
// 键。宿主的上下文快照（Metadata）按只读处理；这些键都不存在时，仍然可以由用量钩子完
// 成关联。
var authIDKeys = []string{
	"auth_id", "AuthID", "authID", "authId", "auth",
	"selected_auth_id", "pinned_auth_id",
}

// AuthIDFromMetadata 以防御方式从响应/流拦截请求携带的宿主上下文快照里取出凭据标识。
func AuthIDFromMetadata(meta map[string]any) string {
	if len(meta) == 0 {
		return ""
	}
	for _, k := range authIDKeys {
		if v, ok := meta[k]; ok {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

// providerIDKeys 是把流或响应拦截调用关联回 provider key 时依次尝试的 metadata 键，供
// skip_provider_on_429 使用。
var providerIDKeys = []string{
	"provider", "Provider", "provider_key", "auth_provider", "AuthProvider", "auth_provider_key",
}

// ProviderFromMetadata 以防御方式从响应/流拦截请求携带的宿主上下文快照里取出
// provider key。
func ProviderFromMetadata(meta map[string]any) string {
	if len(meta) == 0 {
		return ""
	}
	for _, k := range providerIDKeys {
		if v, ok := meta[k]; ok {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}
