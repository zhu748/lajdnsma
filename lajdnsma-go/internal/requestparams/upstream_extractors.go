// 本文件对应 upstream_extractors.py：上游实际生效参数提取
// （Gemini REST / Vertex google-genai / Vertex OpenAI Direct）。
package requestparams

// UpstreamOptions 对应上游提取函数的关键字参数：
// model（Python 接收但未使用，保留以对应签名）、api_version、thinking_source、prefill_fixed。
type UpstreamOptions struct {
	Model          string
	APIVersion     string
	ThinkingSource string
	PrefillFixed   bool
}

// applyEffectiveThinkingFromTC 对应 _apply_effective_thinking_from_tc(tc, thinking_source, out)：
// thinkingConfig 非空字典时按 level / budget / includeThoughts 生成 effective_thinking；
// 否则若 thinking_source 非空，记录 mode=default（"不支持思考" 时为 unsupported）与来源。
func applyEffectiveThinkingFromTC(tc any, thinkingSource string, out Params) {
	if m := asMap(tc); m != nil && len(m) > 0 {
		level, budget, includeThoughts := thinkingConfigFields(m)
		if eff := buildEffectiveThinking(level, budget, includeThoughts, thinkingSource); len(eff) > 0 {
			out["effective_thinking"] = eff
		}
	} else if thinkingSource != "" {
		mode := "default"
		if thinkingSource == "不支持思考" {
			mode = "unsupported"
		}
		out["effective_thinking"] = map[string]any{"mode": mode, "source": thinkingSource}
	}
}

// ExtractFromUpstream 对应 extract_gemini_upstream_params(data)（关键字参数全部取默认值）：
// 从最终发往 generativelanguage.googleapis.com 的 REST JSON payload 提取实际生效参数。
// 入参不会被修改；body 为 nil 时返回空字典。
func ExtractFromUpstream(body map[string]any) Params {
	return ExtractGeminiUpstreamParams(body, UpstreamOptions{})
}

// ExtractGeminiUpstreamParams 对应
// extract_gemini_upstream_params(data, *, model="", api_version=None, thinking_source=None, prefill_fixed=False)。
func ExtractGeminiUpstreamParams(data map[string]any, opts UpstreamOptions) Params {
	if data == nil {
		return Params{}
	}
	out := Params{}
	if opts.APIVersion != "" {
		out["api_version"] = opts.APIVersion
	}
	if opts.PrefillFixed {
		out["prefill_fixed"] = true
	}

	if gen := asMap(pyOr(data["generationConfig"], data["generation_config"], map[string]any{})); gen != nil {
		extractGeminiGenerationFields(gen, out, false)
		applyEffectiveThinkingFromTC(pyOr(gen["thinkingConfig"], gen["thinking_config"]), opts.ThinkingSource, out)
	}

	extractGeminiToolsAndConfig(data, out)
	return out
}

// ExtractVertexUpstreamParams 对应
// extract_vertex_upstream_params(generation_config, *, model="", thinking_source=None, prefill_fixed=False)：
// 从 Vertex AI google-genai SDK 的 snake_case generation_config 提取实际生效参数。
func ExtractVertexUpstreamParams(generationConfig map[string]any, opts UpstreamOptions) Params {
	if generationConfig == nil {
		return Params{}
	}
	out := Params{}
	if opts.PrefillFixed {
		out["prefill_fixed"] = true
	}

	extractGeminiGenerationFields(generationConfig, out, false)
	applyEffectiveThinkingFromTC(generationConfig["thinking_config"], opts.ThinkingSource, out)
	extractGeminiToolsAndConfig(generationConfig, out)
	return out
}

// ExtractOpenAIDirectUpstreamParams 对应 extract_openai_direct_upstream_params(openai_params)：
// 从 Vertex OpenAI Direct 上游参数字典提取实际生效参数。
func ExtractOpenAIDirectUpstreamParams(openaiParams map[string]any) Params {
	if openaiParams == nil {
		return Params{}
	}
	out := Params{}
	if maxTok := posIntOrNone(openaiParams["max_tokens"]); maxTok != nil {
		out["max_output_tokens"] = *maxTok
	}
	for _, attr := range []string{"temperature", "top_p"} {
		if val := numOrNone(openaiParams[attr]); val != nil {
			out[attr] = val
		}
	}
	if cand := posIntOrNone(openaiParams["n"]); cand != nil {
		out["candidate_count"] = *cand
	}
	if seed := intOrNone(openaiParams["seed"]); seed != nil {
		out["seed"] = *seed
	}
	if stopCnt := countStopSequences(openaiParams["stop"]); stopCnt != nil {
		out["stop_count"] = *stopCnt
	}
	if fmt := normalizeResponseFormat(openaiParams["response_format"]); fmt != "" {
		out["response_format"] = fmt
	}
	if tools, ok := pyList(openaiParams["tools"]); ok && len(tools) > 0 {
		out["tools_count"] = len(tools)
	}
	if tcNorm := normalizeToolChoice(openaiParams["tool_choice"]); tcNorm != "" {
		out["tool_choice"] = tcNorm
	}
	if parallel, ok := openaiParams["parallel_tool_calls"].(bool); ok {
		out["parallel_tool_calls"] = parallel
	}
	if effort := cleanLevel(openaiParams["reasoning_effort"]); effort != "" {
		off := thinkingOffLevel(effort)
		mode := "level"
		if off {
			mode = "off"
		}
		out["effective_thinking"] = map[string]any{
			"level":   effort,
			"mode":    mode,
			"enabled": !off,
			"source":  "请求透传",
		}
	}
	return out
}
