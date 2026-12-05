package responses

import (
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/protocol/openai"
)

// FromGemini 对应非流式 Responses 路径：chat 处理器的
// openai_from_Gemini(response, model, stream=False) → openai_chat_to_response_api(chat, payload)。
// model 非空时作为响应 model 回显（即映射后的 normalized_request.model）。
// 结果对象：status 为 completed / incomplete，output 依次为 reasoning 项（有思考内容时）、
// message 项（有正文时）、function_call 项（每个工具调用一个），usage 为
// input_tokens / output_tokens / total_tokens（可能带 output_tokens_details）。
// FromChatResponse 对应 _adapt_json_keepalive 的 converter 部分：把 chat 处理器输出的完整
// chat.completion JSON 转成 Responses response 对象（payload 为原始 Responses 请求，可为 nil）。
func FromChatResponse(chatResponse map[string]any, payload map[string]any) map[string]any {
	return openai.OpenAIChatToResponseAPI(chatResponse, payload)
}

// AdaptErrorResponse 对应 _adapt_json_response(response, converter)：chat 处理器对上游错误
// 返回的 JSON（保留 HTTP 状态码）→ Responses 错误响应对象；error.code 先被改写为 HTTP 状态码，
// 随后成为字符串形式的 code（"502" 等）。
func AdaptErrorResponse(data map[string]any, statusCode int, payload map[string]any) map[string]any {
	if errMap := core.GetMap(data, "error"); errMap != nil {
		errMap["code"] = statusCode
	}
	return openai.OpenAIChatToResponseAPI(data, payload)
}
