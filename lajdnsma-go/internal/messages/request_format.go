package messages

// request_format.go 移植自 Python 项目的 app/utils/request_format.py 的 prepare_request_messages。
// Python 侧在 convert_messages 抛出 ValueError 时转为
// HTTPException(status_code=400, detail=f"Invalid request messages: {exc}")，这里用 ValidationError 携带同样的状态码与文案。

import (
	"context"

	"lajdnsma-go/internal/core"
)

// PrepareRequestMessages 对应 prepare_request_messages(chat_request)：
// gemini 格式请求返回 (true, nil, nil, nil)；OpenAI 格式请求转换为 Gemini contents / systemInstruction。
func PrepareRequestMessages(req *core.Request) (isGemini bool, contents []map[string]any, systemInstruction map[string]any, err error) {
	isGemini, contents, systemInstruction, _, err = PrepareRequestMessagesCtx(context.Background(), req)
	return isGemini, contents, systemInstruction, err
}

// PrepareRequestMessagesCtx 与 PrepareRequestMessages 相同，但把本次请求的 prefill 回显显式返回
// （Python 中由 contextvar 隐式传递），日志也带 ctx。与 Python 一致，它同样会更新包级的 current echo
// （SetCurrentPrefillEcho）以兼容仍读取 CurrentPrefillEcho 的调用方。
func PrepareRequestMessagesCtx(ctx context.Context, req *core.Request) (isGemini bool, contents []map[string]any, systemInstruction map[string]any, prefillEcho string, err error) {
	// Python 的 prefill 回显存放在 contextvar 里，天然按请求隔离；Go 侧是包级状态，
	// 因此每次进入本函数先清空，避免 gemini 格式请求或校验失败时复用上一次请求的回显。
	SetCurrentPrefillEcho("")
	if req == nil {
		return false, nil, nil, "", &ValidationError{Status: 400, Msg: "Invalid request messages: request is required"}
	}
	if req.FormatType == "gemini" {
		return true, nil, nil, "", nil
	}
	var messages []map[string]any
	model := req.Model
	sourceProtocol := ""
	if req.OpenAI != nil {
		messages = req.OpenAI.Messages
		if model == "" {
			model = req.OpenAI.Model
		}
		sourceProtocol = req.OpenAI.SourceProtocol
	}
	// skip_random_string = chat_request.source_protocol in {"claude", "responses"}
	skipRandomString := sourceProtocol == "claude" || sourceProtocol == "responses"
	contents, systemInstruction, prefillEcho, convErr := convertOpenAIMessages(messages, SettingsConvertOptions(ctx, true, model, skipRandomString))
	if convErr != nil {
		// 失败时清除残留的 prefill 回显，避免下一次流式响应误用上一次请求的值。
		SetCurrentPrefillEcho("")
		if ve, ok := convErr.(*ValidationError); ok {
			return false, nil, nil, "", &ValidationError{Status: 400, Msg: "Invalid request messages: " + ve.Msg}
		}
		return false, nil, nil, "", convErr
	}
	SetCurrentPrefillEcho(prefillEcho)
	return false, contents, systemInstruction, prefillEcho, nil
}
