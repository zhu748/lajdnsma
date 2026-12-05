// 对应 app/utils/error_response.py（兼容再导出）与 app/utils/errors.py 中的错误响应构造器。
// 规范实现位于 internal/upstreamerr，这里只做再导出，方便协议层与编排层统一从本包引用。
package openai

import "lajdnsma-go/internal/upstreamerr"

// OpenAIErrorResponse 对应 openai_error_response(message, status_code=500, error_type="server_error", code=None)。
func OpenAIErrorResponse(message string, statusCode int, errorType string, code any) map[string]any {
	return upstreamerr.OpenAIErrorResponse(message, statusCode, errorType, code)
}

// GeminiErrorResponse 对应 gemini_error_response(message, status_code, status)。
func GeminiErrorResponse(message string, statusCode int, status string) map[string]any {
	return upstreamerr.GeminiErrorResponse(message, statusCode, status)
}

// BuildErrorResponse 对应 build_error_response(is_gemini, model, content, stream)：
// 返回 HTTP 状态码、Content-Type 与响应体（流式时为单帧 SSE 文本）。
func BuildErrorResponse(isGemini bool, model, content string, stream bool) (int, string, []byte) {
	return upstreamerr.BuildErrorResponse(isGemini, model, content, stream)
}

// BuildAllKeysFailedResponse 对应 response_loop_helpers.build_all_keys_failed_response：
// 所有密钥均失败时的 503 响应。
func BuildAllKeysFailedResponse(isGemini bool, model string, stream bool) (int, string, []byte) {
	return upstreamerr.BuildErrorResponse(isGemini, model, AllKeysFailedContent, stream)
}

// AllKeysFailedContent 对应 response_loop_helpers.ALL_KEYS_FAILED_CONTENT。
const AllKeysFailedContent = "The model is currently overloaded. Please try again later."
