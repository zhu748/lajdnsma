package debugcapture

// 对应 app/observability/debug_capture/txt_exporter.py：
// 将完整 JSON 调试抓包渲染为便于直接阅读的纯文本（零截断、保留真实换行）。

import (
	"fmt"
	"os"
	"strings"
)

var txtRule = strings.Repeat("=", 80)

func objOrEmpty(v any) *Obj {
	if o := asObj(v); o != nil {
		return o
	}
	return NewObj()
}

// formatParamSummary 对应 _format_param_summary。
func formatParamSummary(summary *Obj) string {
	reqParams := objOrEmpty(firstTruthy(summary, "request_params"))
	effThink := objOrEmpty(firstTruthy(reqParams, "effective_thinking"))
	thinkStr := orElse(get(summary, "thinking_label"), get(reqParams, "thinking_label"), "未指定")
	if source := get(effThink, "source"); truthy(source) {
		thinkStr = pyStr(thinkStr) + " (" + pyStr(source) + ")"
	}
	var maxOutVal any
	if v, ok := summary.Get("max_output_tokens"); ok && v != nil {
		maxOutVal = v
	} else {
		maxOutVal = get(reqParams, "max_output_tokens")
	}
	maxOutStr := "未限制"
	if maxOutVal != nil {
		maxOutStr = pyStr(maxOutVal)
	}
	parts := []string{"思考=" + pyStr(thinkStr), "最大输出=" + maxOutStr}
	if v := get(reqParams, "temperature"); v != nil {
		parts = append(parts, "温度="+pyStr(v))
	}
	if v := get(reqParams, "top_p"); v != nil {
		parts = append(parts, "topP="+pyStr(v))
	}
	if v := get(reqParams, "tools_count"); truthy(v) {
		parts = append(parts, "工具声明="+pyStr(v))
	}
	if truthy(get(reqParams, "search_enabled")) {
		parts = append(parts, "联网搜索=开")
	}
	if truthy(get(reqParams, "prefill_fixed")) {
		parts = append(parts, "Prefill补丁=已应用")
	}
	return strings.Join(parts, " | ")
}

// FormatRecordAsTxt 对应 format_record_as_txt(path)：读取完整 JSON 调试抓包文件并渲染为纯文本报告。
func FormatRecordAsTxt(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return FormatRecordBytesAsTxt(raw)
}

// FormatRecordBytesAsTxt 用一段 JSON 字节渲染纯文本报告。
func FormatRecordBytesAsTxt(raw []byte) (string, error) {
	doc, err := parseJSON(raw)
	if err != nil {
		return "", err
	}
	return FormatDocumentAsTxt(doc), nil
}

// FormatDocumentAsTxt 把已解析的抓包文档（*Obj 或 map[string]any）渲染为纯文本报告。
func FormatDocumentAsTxt(doc any) string {
	d := objOrEmpty(doc)
	summary := objOrEmpty(firstTruthy(d, "summary"))
	modelResp := objOrEmpty(firstTruthy(d, "model_response"))
	attempts := asList(firstTruthy(d, "upstream_attempts"))
	clientReq := objOrEmpty(firstTruthy(d, "client_request"))
	clientResp := objOrEmpty(firstTruthy(d, "client_response"))
	dump2 := func(v any) string { return pyDumps(v, 2) }

	lines := []string{
		txtRule,
		"Hajimi 调试抓包报告（完整未截断）",
		txtRule,
		"请求编号: " + pyStr(getOr(summary, "request_id", "")),
		"捕获时间: " + pyStr(getOr(summary, "captured_at", "")),
		"结束时间: " + pyStr(getOr(summary, "ended_at", "")),
		"耗时(ms): " + pyStr(getOr(summary, "duration_ms", "")),
		"接口路径: " + pyStr(getOr(summary, "method", "")) + " " + pyStr(getOr(summary, "path", "")) + " (" + pyStr(getOr(summary, "protocol", "")) + ")",
		"路由后端: " + pyStr(getOr(summary, "backend", "")) + " | 来源: " + pyStr(getOr(summary, "source", "")) + " | 类型: " + pyStr(getOr(summary, "request_type", "")),
		"模型名称: 请求=" + pyStr(orElse(get(summary, "requested_model"), "(原生)")) + " -> 实际=" + pyStr(getOr(summary, "model", "")),
		"生成参数: " + formatParamSummary(summary),
		"结果状态: " + pyStr(getOr(summary, "outcome", "")) + " | HTTP " + pyStr(getOr(summary, "status_code", "")) + " | 结束原因: " + pyStr(getOr(summary, "finish_reason", "")),
		"尝试次数: " + pyStr(getOr(summary, "attempt_count", int64(0))),
		"Token用量: " + pyDumps(get(summary, "usage"), -1),
		"",
		txtRule,
		"一、模型具体回复（未截断）",
		txtRule,
	}
	if reasoning := get(modelResp, "reasoning"); truthy(reasoning) {
		lines = append(lines, fmt.Sprintf("--- 思考过程（共 %d 字符） ---", pyLen(reasoning)), pyStr(reasoning), "")
	}
	lines = append(lines,
		fmt.Sprintf("--- 回复正文（共 %d 字符） ---", pyLen(orElse(get(modelResp, "text"), ""))),
		pyStr(orElse(get(modelResp, "text"), "(无文本正文)")),
		"",
	)
	if toolCalls := get(modelResp, "tool_calls"); truthy(toolCalls) {
		lines = append(lines, fmt.Sprintf("--- 工具调用（共 %d 项） ---", pyLen(toolCalls)), dump2(toolCalls), "")
	}

	lines = append(lines,
		txtRule,
		fmt.Sprintf("二、上游收到的具体请求与原始响应（共 %d 次尝试，未截断）", len(attempts)),
		txtRule,
	)
	if len(attempts) == 0 {
		lines = append(lines, "(本次请求未发起上游调用，例如命中缓存或参数校验拦截)", "")
	}
	for idx, item := range attempts {
		att := objOrEmpty(item)
		req := objOrEmpty(firstTruthy(att, "request"))
		resp := objOrEmpty(firstTruthy(att, "response"))
		lines = append(lines,
			fmt.Sprintf("---------------- 上游尝试 #%d (%s) ----------------", idx+1, pyStr(getOr(att, "attempt_id", ""))),
			"后端: "+pyStr(getOr(att, "backend", ""))+" | 模型: "+pyStr(getOr(att, "model", ""))+" | 密钥: "+pyStr(getOr(att, "key", ""))+" | 流式: "+pyStr(getOr(att, "streaming", false)),
			"结果: "+pyStr(getOr(att, "outcome", ""))+" | HTTP "+pyStr(getOr(att, "status_code", ""))+" | 耗时(ms): "+pyStr(getOr(att, "duration_ms", "")),
		)
		if reason := get(att, "reason"); truthy(reason) {
			lines = append(lines, "原因: "+pyStr(reason))
		}
		if errText := get(att, "error"); truthy(errText) {
			lines = append(lines, "异常: "+pyStr(errText))
		}
		lines = append(lines,
			"",
			"[上游收到的具体请求]",
			"Method: "+pyStr(getOr(req, "method", "")),
			"URL: "+pyStr(getOr(req, "url", "")),
			"Headers: "+dump2(orElse(get(req, "headers"), NewObj())),
			"Body:",
			dump2(get(req, "body")),
			"",
			"[上游原始响应]",
			"Status: "+pyStr(getOr(resp, "status_code", "")),
			"Headers: "+dump2(orElse(get(resp, "headers"), NewObj())),
		)
		if reasoning := get(resp, "reasoning"); truthy(reasoning) {
			lines = append(lines, "[上游思考正文]", pyStr(reasoning), "")
		}
		if text := get(resp, "text"); truthy(text) {
			lines = append(lines, "[上游回复正文]", pyStr(text), "")
		}
		if toolCalls := get(resp, "tool_calls"); truthy(toolCalls) {
			lines = append(lines, "[上游工具调用]", dump2(toolCalls), "")
		}
		if rawErr, ok := resp.Get("raw_error_body"); ok && rawErr != nil {
			lines = append(lines, "[上游错误响应原文]", pyStr(rawErr), "")
		}
		if rawResp, ok := resp.Get("raw_response"); ok && rawResp != nil {
			lines = append(lines, "[上游原始响应 JSON]", dump2(rawResp), "")
		}
		if rawChunks := get(resp, "raw_chunks"); truthy(rawChunks) {
			lines = append(lines, fmt.Sprintf("[上游流式原始分片（共 %d 帧）]", pyLen(rawChunks)), dump2(rawChunks), "")
		}
	}

	body := "Body:"
	bodyValue := dump2(get(clientReq, "body"))
	if v, ok := clientReq.Get("body"); !ok || v == nil {
		bodyValue = pyStr(orElse(get(clientReq, "raw_body"), "(空)"))
	}
	lines = append(lines,
		txtRule,
		"三、客户端发往网关的原始请求（未截断）",
		txtRule,
		"Headers: "+dump2(orElse(get(clientReq, "headers"), NewObj())),
		body,
		bodyValue,
		"",
		txtRule,
		"四、网关返回给客户端的完整响应（未截断）",
		txtRule,
		"Status: "+pyStr(getOr(clientResp, "status_code", ""))+" | Content-Type: "+pyStr(getOr(clientResp, "media_type", "")),
		"Raw Body:",
		pyStr(orElse(get(clientResp, "raw_body"), "(空)")),
		"",
	)
	return strings.Join(lines, "\n")
}
