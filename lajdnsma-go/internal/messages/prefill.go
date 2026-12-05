package messages

// prefill.go 对应 Python 中围绕 prefill 的"状态与配置"部分：
//   - app/features/prefill/echo_filter.py 的 contextvar：set_current_prefill_echo / get_current_prefill_echo
//   - GeminiClient.convert_messages / gemini.py 流式与非流式路径里对
//     settings.PREFILL_FIX / PREFILL_FIX_STRIP_ECHO / PREFILL_FIX_MODELS / PREFILL_FIX_EXCLUDE_MODELS 的使用
// Python 用 contextvar 在一次请求内隐式传递"本次请求的 prefill 回显"；Go 侧提供等价的包级函数
//（SetCurrentPrefillEcho / CurrentPrefillEcho，互斥锁保护）以保持兼容，同时推荐调用方显式传递
// 请求作用域的 PrefillState。

import (
	"context"
	"sync"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
)

var currentEcho struct {
	sync.Mutex
	echo string
}

// SetCurrentPrefillEcho 对应 set_current_prefill_echo(prefill)：记录本次请求期望模型回显的 prefill 文本；
// 空字符串表示本请求没有应用 prefill 修复（Python 传 None）。
func SetCurrentPrefillEcho(echo string) {
	currentEcho.Lock()
	currentEcho.echo = echo
	currentEcho.Unlock()
}

// CurrentPrefillEcho 对应 get_current_prefill_echo()：没有记录时返回空字符串。
func CurrentPrefillEcho() string {
	currentEcho.Lock()
	defer currentEcho.Unlock()
	return currentEcho.echo
}

// GetCurrentPrefillEcho 是 CurrentPrefillEcho 的别名（名称对齐 Python）。
func GetCurrentPrefillEcho() string { return CurrentPrefillEcho() }

// PrefillFixEnabled 对应 bool(settings.PREFILL_FIX)。
func PrefillFixEnabled() bool { return config.Get().PrefillFix }

// PrefillStripEchoEnabled 对应 bool(settings.PREFILL_FIX_STRIP_ECHO)。
func PrefillStripEchoEnabled() bool { return config.Get().PrefillFixStripEcho }

// PrefillPrompt 对应 settings.PREFILL_FIX_PROMPT or DEFAULT_PREFILL_FIX_PROMPT。
func PrefillPrompt() string {
	if prompt := config.Get().PrefillFixPrompt; prompt != "" {
		return prompt
	}
	return DefaultPrefillFixPrompt
}

// ShouldApplyPrefill 对应 convert_openai_messages 里的判断：
//
//	prefill_fix_enabled and model and needs_model_turn_fix(
//	    model, extra_include=settings.PREFILL_FIX_MODELS or (), exclude=settings.PREFILL_FIX_EXCLUDE_MODELS or ())
func ShouldApplyPrefill(model string) bool {
	if !PrefillFixEnabled() || model == "" {
		return false
	}
	s := config.Get()
	return NeedsModelTurnFix(model, s.PrefillFixModels, s.PrefillFixExcludeModels)
}

// PrefillState 是请求作用域的 prefill 回显状态，替代 Python 的 contextvar。
type PrefillState struct {
	mu    sync.Mutex
	model string
	echo  string
}

// NewPrefillState 为一次请求创建状态；model 用于判断是否应用 prefill 修复。
func NewPrefillState(model string) *PrefillState {
	return &PrefillState{model: model}
}

// Model 返回创建时的模型名。
func (s *PrefillState) Model() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.model
}

// SetEcho 记录本次请求的 prefill 回显（空字符串表示没有）。
func (s *PrefillState) SetEcho(echo string) {
	s.mu.Lock()
	s.echo = echo
	s.mu.Unlock()
}

// Echo 返回本次请求的 prefill 回显；空字符串表示未应用 prefill 修复。
func (s *PrefillState) Echo() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.echo
}

// Applied 表示本次请求是否应用了 prefill 修复。
func (s *PrefillState) Applied() bool { return s.Echo() != "" }

// NewFilter 按全局 PREFILL_FIX_STRIP_ECHO 开关创建回显过滤器，等价于 Python 流式路径的
// PrefillEchoStreamFilter(get_current_prefill_echo() if settings.PREFILL_FIX_STRIP_ECHO else "")。
func (s *PrefillState) NewFilter() *EchoStreamFilter {
	echo := s.Echo()
	if !PrefillStripEchoEnabled() {
		echo = ""
	}
	return NewEchoStreamFilter(echo)
}

// ExpectedEcho 在不修改任何状态的情况下，按当前全局配置计算这批消息会产生的 prefill 回显
// （与 ConvertOpenAIMessages 对同一批消息的计算结果一致）。
func (s *PrefillState) ExpectedEcho(messages []map[string]any) string {
	model := s.Model()
	if !ShouldApplyPrefill(model) {
		return ""
	}
	opt := SettingsConvertOptions(context.Background(), true, model, false)
	opt.LogFn = nil
	_, _, echo, err := convertOpenAIMessages(messages, opt)
	if err != nil {
		return ""
	}
	return echo
}

// Prepare 计算并记录这批消息的 prefill 回显，返回是否应用了 prefill 修复。
func (s *PrefillState) Prepare(messages []map[string]any) bool {
	echo := s.ExpectedEcho(messages)
	s.SetEcho(echo)
	return echo != ""
}

// Strip 对非流式响应去除回显（见 StripEchoFromResponse）。
func (s *PrefillState) Strip(resp *core.GeminiResponse) *core.GeminiResponse {
	return StripEchoFromResponse(resp, s.Echo())
}
