// Package requestparams 对应 Python 的 app/observability/request_params/
// （schema.py、client_extractors.py、upstream_extractors.py）：
// 从客户端请求体 / 上游请求体提取可观测的请求参数元信息（协议、模型后缀、采样参数、
// 思考强度、工具与图片数量等），不包含任何提示词内容；并提供默认值、合并与思考强度标签原语。
//
// 本文件对应 schema.py：请求参数提取共享模式、标量归一化与合并原语（纯标准库，零外部依赖）。
package requestparams

import (
	"bytes"
	"math"
	"sort"
	"strconv"
	"strings"

	"lajdnsma-go/internal/core"
)

// Params 对应 Python 的 dict[str, Any] 参数字典。
// 键名与 Python 完全一致（Vue 仪表盘按这些键读取），嵌套字典统一使用 map[string]any。
type Params map[string]any

// 协议标签（protocol_label_from_path 的返回值）。
const (
	ProtocolChat      = "Chat"
	ProtocolResponses = "Responses"
	ProtocolClaude    = "Claude"
	ProtocolGemini    = "Gemini"
	ProtocolEmbedding = "Embedding"
)

// schemaKeys 对应 default_request_params 的键插入顺序，也是 Params 序列化时采用的固定顺序。
var schemaKeys = []string{
	"protocol",
	"api_version",
	"stream_requested",
	"message_count",
	"has_system_prompt",
	"image_count",
	"cache_key_prefix",
	"requested_max_output_tokens",
	"max_output_tokens",
	"requested_thinking",
	"effective_thinking",
	"thinking_label",
	"temperature",
	"top_p",
	"top_k",
	"candidate_count",
	"seed",
	"stop_count",
	"presence_penalty",
	"frequency_penalty",
	"response_format",
	"tools_count",
	"tool_choice",
	"parallel_tool_calls",
	"search_enabled",
	"prefill_fixed",
}

// schemaKeySet 供 MarshalJSON 判定额外键。
var schemaKeySet = func() map[string]bool {
	set := make(map[string]bool, len(schemaKeys))
	for _, key := range schemaKeys {
		set[key] = true
	}
	return set
}()

// ProtocolLabelFromPath 对应 protocol_label_from_path(path)：按请求路径推断协议标签。
func ProtocolLabelFromPath(path string) string {
	return ProtocolLabelFromPathAndSource(path, "")
}

// ProtocolLabelFromPathAndSource 对应 protocol_label_from_path(path, source_protocol=None)：
// 显式来源协议优先（responses/claude/gemini/embedding/chat，不区分大小写），否则按路径关键字推断。
func ProtocolLabelFromPathAndSource(path, sourceProtocol string) string {
	if sourceProtocol != "" {
		switch strings.ToLower(strings.TrimSpace(sourceProtocol)) {
		case "responses":
			return ProtocolResponses
		case "claude":
			return ProtocolClaude
		case "gemini":
			return ProtocolGemini
		case "embedding":
			return ProtocolEmbedding
		case "chat":
			return ProtocolChat
		}
	}
	switch {
	case strings.Contains(path, "/responses"):
		return ProtocolResponses
	case strings.Contains(path, "/messages"):
		return ProtocolClaude
	case strings.Contains(path, "/models/"):
		return ProtocolGemini
	case strings.Contains(path, "embedding") || strings.Contains(path, "/vector/"):
		return ProtocolEmbedding
	}
	return ProtocolChat
}

// intOrNone 对应 _int_or_none(value)：bool/None/非整数返回 nil；整数值 float 转为 int。
func intOrNone(v any) *int {
	i, ok := pyIntValue(v)
	if !ok {
		return nil
	}
	return &i
}

// posIntOrNone 对应 _pos_int_or_none(value)：仅正整数有效。
func posIntOrNone(v any) *int {
	iv := intOrNone(v)
	if iv == nil || *iv <= 0 {
		return nil
	}
	return iv
}

// numOrNone 对应 _num_or_none(value)：int 原样返回；有限 float 四舍五入到 4 位小数；
// bool/None/其它类型返回 nil。
func numOrNone(v any) any {
	switch t := v.(type) {
	case int:
		return t
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return nil
		}
		return round4(t)
	}
	return nil
}

// boolOrNone 对应 _bool_or_none(value)。
func boolOrNone(v any) *bool {
	if b, ok := v.(bool); ok {
		return &b
	}
	return nil
}

// cleanLevel 对应 _clean_level(value)：去空白、转小写；空串对应 Python 的 None。
func cleanLevel(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(s))
}

// extractAPIVersion 对应 _extract_api_version(path)：路径形如 /v1beta/models/... 时返回版本号，否则返回 ""（None）。
func extractAPIVersion(path string) string {
	for _, ver := range []string{"v1beta", "v1alpha", "v1"} {
		if strings.Contains(path, "/"+ver+"/models/") {
			return ver
		}
	}
	return ""
}

// extractGeminiModelFromPath 对应 _extract_gemini_model_from_path(path)。
func extractGeminiModelFromPath(path string) string {
	if !strings.Contains(path, "/models/") {
		return ""
	}
	rest := strings.SplitN(path, "/models/", 2)[1]
	return strings.TrimSpace(strings.SplitN(rest, ":", 2)[0])
}

// countImagesInContent 对应 _count_images_in_content(content)：
// 统计消息内容中 image_url / input_image / image 类型部件以及 image/* 的 inlineData / fileData。
func countImagesInContent(content any) int {
	parts := core.AsSlice(content)
	if parts == nil {
		return 0
	}
	total := 0
	for _, raw := range parts {
		part, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		ptype := part["type"]
		if ptype == "image_url" || ptype == "input_image" || ptype == "image" {
			total++
			continue
		}
		if _, ok := part["image_url"]; ok {
			total++
			continue
		}
		switch {
		case keyIn(part, "inlineData"), keyIn(part, "inline_data"):
			if partHasImageMIME(part, "inlineData", "inline_data") {
				total++
			}
		case keyIn(part, "fileData"), keyIn(part, "file_data"):
			if partHasImageMIME(part, "fileData", "file_data") {
				total++
			}
		}
	}
	return total
}

func keyIn(m map[string]any, key string) bool {
	_, ok := m[key]
	return ok
}

// partHasImageMIME 对应 `str(x.get("mimeType") or x.get("mime_type") or "").startswith("image/")`。
func partHasImageMIME(part map[string]any, camelKey, snakeKey string) bool {
	meta := asMap(pyOr(part[camelKey], part[snakeKey]))
	if meta == nil {
		return false
	}
	mime := core.AsString(pyOr(meta["mimeType"], meta["mime_type"]))
	return strings.HasPrefix(mime, "image/")
}

// normalizeToolChoice 对应 _normalize_tool_choice(choice)：返回 ""（None）或归一化后的工具选择描述。
func normalizeToolChoice(choice any) string {
	switch c := choice.(type) {
	case nil:
		return ""
	case string:
		return strings.ToLower(strings.TrimSpace(c))
	case map[string]any:
		ctype := strings.ToLower(strings.TrimSpace(core.AsString(pyOr(c["type"], ""))))
		switch ctype {
		case "auto", "none", "required", "any":
			return ctype
		case "function":
			fn := asMap(c["function"])
			if fn == nil {
				fn = map[string]any{}
			}
			if name, ok := pyOr(fn["name"], c["name"]).(string); ok && name != "" {
				return "function:" + name
			}
			return "function"
		case "tool":
			if name, ok := c["name"].(string); ok && name != "" {
				return "tool:" + name
			}
			return "tool"
		}
		if ctype == "function_calling_config" || keyIn(c, "mode") {
			mode := strings.ToLower(strings.TrimSpace(core.AsString(pyOr(c["mode"], ""))))
			if mode != "" {
				if allowed := core.AsSlice(pyOr(c["allowed_function_names"], c["allowedFunctionNames"])); allowed != nil && len(allowed) > 0 {
					return mode + "(" + itoa(len(allowed)) + ")"
				}
			}
			return mode
		}
	}
	return ""
}

// normalizeResponseFormat 对应 _normalize_response_format(value)：
// 字符串去空白；字典优先递归处理 format 子字典，否则取非空 type；其它返回 ""（None）。
func normalizeResponseFormat(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		if f := asMap(v["format"]); f != nil {
			return normalizeResponseFormat(f)
		}
		if rtype, ok := v["type"].(string); ok {
			if trimmed := strings.TrimSpace(rtype); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// countStopSequences 对应 _count_stop_sequences(stop)：None → nil；字符串按是否为空记 1/0；列表记长度；其它 → nil。
func countStopSequences(stop any) *int {
	switch s := stop.(type) {
	case nil:
		return nil
	case string:
		n := 0
		if s != "" {
			n = 1
		}
		return &n
	case []any:
		n := len(s)
		return &n
	}
	return nil
}

// buildEffectiveThinking 对应 _build_effective_thinking(level, budget, include_thoughts, thinking_source)。
// level 优先于 budget；两者都缺省时仅记录 include_thoughts / source（可能为空字典）。
func buildEffectiveThinking(level string, budget *int, includeThoughts *bool, thinkingSource string) map[string]any {
	eff := map[string]any{}
	if level != "" {
		eff["level"] = level
		eff["mode"] = "level"
		eff["enabled"] = true
	} else if budget != nil {
		eff["budget"] = *budget
		switch *budget {
		case 0:
			eff["mode"] = "off"
		case -1:
			eff["mode"] = "dynamic"
		default:
			eff["mode"] = "budget"
		}
		eff["enabled"] = *budget != 0
	}
	if includeThoughts != nil {
		eff["include_thoughts"] = *includeThoughts
	}
	if thinkingSource != "" {
		eff["source"] = thinkingSource
	}
	return eff
}

// extractGeminiGenerationFields 对应 _extract_gemini_generation_fields(gen, out, record_requested_max=False)：
// 从 Gemini camelCase / snake_case generationConfig 提取通用采样与上限字段。
func extractGeminiGenerationFields(gen map[string]any, out Params, recordRequestedMax bool) {
	if maxOut := posIntOrNone(pyOr(gen["maxOutputTokens"], gen["max_output_tokens"])); maxOut != nil {
		if recordRequestedMax {
			out["requested_max_output_tokens"] = *maxOut
		}
		out["max_output_tokens"] = *maxOut
	}

	for _, pair := range [][2]string{
		{"temperature", "temperature"},
		{"topP", "top_p"},
		{"top_p", "top_p"},
		{"topK", "top_k"},
		{"top_k", "top_k"},
		{"presencePenalty", "presence_penalty"},
		{"presence_penalty", "presence_penalty"},
		{"frequencyPenalty", "frequency_penalty"},
		{"frequency_penalty", "frequency_penalty"},
	} {
		if val := numOrNone(gen[pair[0]]); val != nil {
			out[pair[1]] = val
		}
	}

	if cand := posIntOrNone(pyOr(gen["candidateCount"], gen["candidate_count"])); cand != nil {
		out["candidate_count"] = *cand
	}
	if seed := intOrNone(gen["seed"]); seed != nil {
		out["seed"] = *seed
	}
	if stopCnt := countStopSequences(pyOr(gen["stopSequences"], gen["stop_sequences"])); stopCnt != nil {
		out["stop_count"] = *stopCnt
	}
	mime := pyOr(gen["responseMimeType"], gen["response_mime_type"])
	schema := pyOr(gen["responseJsonSchema"], gen["response_json_schema"], gen["responseSchema"])
	if s, ok := mime.(string); ok && s != "" {
		if schema != nil {
			out["response_format"] = "json_schema"
		} else {
			out["response_format"] = s
		}
	}
}

// extractGeminiToolsAndConfig 对应 _extract_gemini_tools_and_config(container, out)：
// tools 中 googleSearch 标记联网搜索、functionDeclarations 累计工具数量；toolConfig.functionCallingConfig 归一为 tool_choice。
// Python 另有针对 google-genai SDK 对象（非 dict）的 getattr 分支，JSON 数据中不存在，Go 侧不适用。
func extractGeminiToolsAndConfig(container map[string]any, out Params) {
	if tools := core.AsSlice(pyOr(container["tools"], []any{})); tools != nil {
		fnCount := 0
		for _, raw := range tools {
			tool, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if keyIn(tool, "googleSearch") || keyIn(tool, "google_search") {
				out["search_enabled"] = true
			}
			if decls := core.AsSlice(pyOr(tool["functionDeclarations"], tool["function_declarations"], []any{})); decls != nil {
				fnCount += len(decls)
			}
		}
		if fnCount > 0 {
			out["tools_count"] = fnCount
		}
	}

	if tcfg := asMap(pyOr(container["toolConfig"], container["tool_config"])); tcfg != nil {
		fcfg := pyOr(tcfg["functionCallingConfig"], tcfg["function_calling_config"])
		if tcNorm := normalizeToolChoice(fcfg); tcNorm != "" {
			out["tool_choice"] = tcNorm
		}
	}
}

// thinkingConfigFields 读取 Gemini thinkingConfig 的 level / budget / includeThoughts，
// camelCase 键存在时优先（`tc.get("thinkingBudget") if "thinkingBudget" in tc else tc.get("thinking_budget")`）。
func thinkingConfigFields(tc map[string]any) (level string, budget *int, includeThoughts *bool) {
	level = cleanLevel(pyOr(tc["thinkingLevel"], tc["thinking_level"]))
	budgetRaw := tc["thinking_budget"]
	if v, ok := tc["thinkingBudget"]; ok {
		budgetRaw = v
	}
	budget = intOrNone(budgetRaw)
	incRaw := tc["include_thoughts"]
	if v, ok := tc["includeThoughts"]; ok {
		incRaw = v
	}
	includeThoughts = boolOrNone(incRaw)
	return level, budget, includeThoughts
}

// FormatThinkingLabel 对应 format_thinking_label(thinking)：把 requested_thinking / effective_thinking
// 字典格式化为中文思考强度标签；无法识别时返回 ""。
// 入参可为 Params、map[string]any 或 nil。
func FormatThinkingLabel(thinking any) string {
	m := asMap(thinking)
	if m == nil || len(m) == 0 {
		return ""
	}
	mode, _ := m["mode"].(string)
	level := cleanLevel(m["level"])
	budget := intOrNone(m["budget"])
	enabled, hasEnabled := m["enabled"].(bool)

	switch {
	case mode == "unsupported":
		return "不支持思考"
	case level != "":
		return "等级 " + level
	case budget != nil:
		switch *budget {
		case 0:
			return "关闭 (0)"
		case -1:
			return "动态 (-1)"
		}
		return "预算 " + formatThousands(*budget)
	case hasEnabled && !enabled:
		return "关闭"
	case mode == "default":
		return "模型默认"
	case hasEnabled && enabled:
		return "已启用"
	}
	return ""
}

// computeThinkingLabel 对应 _compute_thinking_label(params)：effective_thinking 优先，其次 requested_thinking。
func computeThinkingLabel(params Params) string {
	for _, key := range []string{"effective_thinking", "requested_thinking"} {
		if section := asMap(params[key]); section != nil && len(section) > 0 {
			if label := FormatThinkingLabel(section); label != "" {
				return label
			}
		}
	}
	return ""
}

// DefaultRequestParams 对应 default_request_params(path)：返回带全部默认键的参数字典。
func DefaultRequestParams(path string) Params {
	var streamRequested any
	switch {
	case strings.Contains(path, ":streamGenerateContent"):
		streamRequested = true
	case strings.Contains(path, ":generateContent"):
		streamRequested = false
	}
	out := Params{
		"protocol":                    ProtocolLabelFromPath(path),
		"api_version":                 nil,
		"stream_requested":            streamRequested,
		"message_count":               nil,
		"has_system_prompt":           nil,
		"image_count":                 0,
		"cache_key_prefix":            nil,
		"requested_max_output_tokens": nil,
		"max_output_tokens":           nil,
		"requested_thinking":          map[string]any{},
		"effective_thinking":          map[string]any{},
		"thinking_label":              "",
		"temperature":                 nil,
		"top_p":                       nil,
		"top_k":                       nil,
		"candidate_count":             nil,
		"seed":                        nil,
		"stop_count":                  nil,
		"presence_penalty":            nil,
		"frequency_penalty":           nil,
		"response_format":             nil,
		"tools_count":                 0,
		"tool_choice":                 nil,
		"parallel_tool_calls":         nil,
		"search_enabled":              false,
		"prefill_fixed":               false,
	}
	if apiVer := extractAPIVersion(path); apiVer != "" {
		out["api_version"] = apiVer
	}
	return out
}

// dictMerge 对应 _dict_merge(target, patch)：None 值与空字典跳过；字典值递归合并，其它值直接覆盖。
// 与 Python 不同的是写入 target 的值均为深拷贝，不与 patch 共享容器。
func dictMerge(target map[string]any, patch map[string]any) {
	for key, value := range patch {
		if value == nil {
			continue
		}
		if sub := asMap(value); sub != nil {
			if len(sub) == 0 {
				continue
			}
			if existing := asMap(target[key]); existing != nil {
				mergedSub := copyMap(existing)
				dictMerge(mergedSub, sub)
				target[key] = mergedSub
			} else {
				target[key] = copyMap(sub)
			}
			continue
		}
		target[key] = deepCopyValue(value)
	}
}

// Merge 对应 merge_request_params(base, updates)：
// 以 base（nil 时取 default_request_params("")）为底合并 updates，返回新字典，不修改入参。
// 合并规则：None 值忽略；requested_thinking 递归合并；effective_thinking 整体替换并剔除 None；
// search_enabled / prefill_fixed 取逻辑或；image_count 取最大值；tools_count 仅正值可覆盖非空旧值；
// presence_penalty / frequency_penalty 的 0 在旧值存在时才写入；requested_max_output_tokens 首次写入后不再变化；
// 最后补齐 max_output_tokens 并重算 thinking_label。
func Merge(base, extra Params) Params {
	return mergeRequestParams(base, extra, "")
}

// NormalizeForPath 以 default_request_params(path) 为底合并 p（对应 RequestReport 的
// default_request_params(path) + record_params 链），得到键齐全、顺序固定的参数字典；
// protocol 为空时回退为路径对应的协议标签。
func NormalizeForPath(path string, p Params) Params {
	result := mergeRequestParams(nil, p, path)
	// 对应 RequestReport.snapshot 的 `params.get("protocol") or protocol_label_from_path(path)`。
	if !pyTruthy(result["protocol"]) {
		result["protocol"] = ProtocolLabelFromPath(path)
	}
	return result
}

// Normalize 对应 NormalizeForPath("", p)：用默认值补齐 p 的全部键并按 schema 顺序输出。
func Normalize(p Params) Params {
	return NormalizeForPath("", p)
}

func mergeRequestParams(base, updates Params, defaultPath string) Params {
	var result Params
	if base != nil {
		result = make(Params, len(base))
		for k, v := range base {
			result[k] = deepCopyValue(v)
		}
	} else {
		result = DefaultRequestParams(defaultPath)
	}
	if len(updates) == 0 {
		result["thinking_label"] = computeThinkingLabel(result)
		return result
	}

	// Python 依赖 updates 的插入顺序处理这两个互相影响的键；Go 的 map 无序，
	// 这里固定按提取器的插入顺序（requested_max_output_tokens 先于 max_output_tokens）处理。
	for _, key := range []string{"requested_max_output_tokens", "max_output_tokens"} {
		if value, ok := updates[key]; ok {
			applyParamUpdate(result, key, value)
		}
	}
	for key, value := range updates {
		if key == "requested_max_output_tokens" || key == "max_output_tokens" {
			continue
		}
		applyParamUpdate(result, key, value)
	}

	if result["max_output_tokens"] == nil && result["requested_max_output_tokens"] != nil {
		result["max_output_tokens"] = result["requested_max_output_tokens"]
	}
	result["thinking_label"] = computeThinkingLabel(result)
	return result
}

// applyParamUpdate 对应 merge_request_params 循环体内对单个 key 的处理。
func applyParamUpdate(result Params, key string, value any) {
	switch {
	case key == "requested_thinking" && asMap(value) != nil:
		sub := asMap(value)
		if len(sub) > 0 {
			// Python：dict(result.get("requested_thinking") or {})；旧值非字典时视为空字典。
			existing := asMap(result[key])
			if existing == nil {
				existing = map[string]any{}
			}
			merged := copyMap(existing)
			dictMerge(merged, sub)
			result[key] = merged
		}
	case key == "effective_thinking" && asMap(value) != nil:
		sub := asMap(value)
		if len(sub) > 0 {
			eff := make(map[string]any, len(sub))
			for k, v := range sub {
				if v != nil {
					eff[k] = deepCopyValue(v)
				}
			}
			result[key] = eff
		}
	case key == "search_enabled" || key == "prefill_fixed":
		result[key] = pyTruthy(result[key]) || pyTruthy(value)
	case key == "image_count":
		if n, ok := pyIntValue(value); ok {
			result[key] = maxInt(intOrZero(result[key]), n)
		}
	case key == "tools_count":
		if n, ok := pyIntValue(value); ok && (n > 0 || !pyTruthy(result[key])) {
			result[key] = n
		}
	case key == "presence_penalty" || key == "frequency_penalty":
		if num := numOrNone(value); num != nil {
			if !numIsZero(num) || result[key] != nil {
				result[key] = num
			}
		}
	case key == "requested_max_output_tokens":
		if iv := posIntOrNone(value); iv != nil && result[key] == nil {
			result[key] = *iv
		}
	case key == "max_output_tokens":
		if iv := posIntOrNone(value); iv != nil {
			result[key] = *iv
			if result["requested_max_output_tokens"] == nil {
				result["requested_max_output_tokens"] = *iv
			}
		}
	case value != nil:
		result[key] = deepCopyValue(value)
	}
}

// intOrZero 对应 `int(result.get(key) or 0)`：假值取 0；数字截断取整；数字字符串按 int() 解析。
func intOrZero(v any) int {
	if !pyTruthy(v) {
		return 0
	}
	if n, ok := pyIntValue(v); ok {
		return n
	}
	if f, ok := v.(float64); ok {
		return int(f)
	}
	if s, ok := v.(string); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return n
		}
	}
	return 0
}

func numIsZero(num any) bool {
	switch t := num.(type) {
	case int:
		return t == 0
	case float64:
		return t == 0
	}
	return false
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func itoa(n int) string {
	return strconv.Itoa(n)
}

// Schema 返回 schema 键的有序定义（键名 + 默认值），供仪表盘或调试展示使用。
// Python 侧并不存在独立的参数 schema 表，这里的顺序即 default_request_params 的键顺序。
func Schema() []map[string]any {
	def := DefaultRequestParams("")
	out := make([]map[string]any, 0, len(schemaKeys))
	for _, key := range schemaKeys {
		out = append(out, map[string]any{"key": key, "default": deepCopyValue(def[key])})
	}
	return out
}

// Clone 对应 copy.deepcopy(params)：深拷贝参数字典（含嵌套字典与切片）。
func Clone(p Params) Params {
	if p == nil {
		return nil
	}
	out := make(Params, len(p))
	for k, v := range p {
		out[k] = deepCopyValue(v)
	}
	return out
}

// OrderedKeys 返回 p 的键序列：schema 键按 default_request_params 顺序在前，其余键按字母序在后。
func OrderedKeys(p Params) []string {
	var extras []string
	for key := range p {
		if !schemaKeySet[key] {
			extras = append(extras, key)
		}
	}
	sort.Strings(extras)
	keys := make([]string, 0, len(p))
	for _, key := range schemaKeys {
		if _, ok := p[key]; ok {
			keys = append(keys, key)
		}
	}
	return append(keys, extras...)
}

// MarshalJSON 按 schema 顺序输出键（对应 Python dict 的插入顺序），其余键按字母序追加；
// nil 字典输出 "{}"。嵌套值沿用 core.MarshalJSON（不转义 HTML、不转义非 ASCII）。
func (p Params) MarshalJSON() ([]byte, error) {
	if p == nil {
		return []byte("{}"), nil
	}
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, key := range OrderedKeys(p) {
		if i > 0 {
			buf.WriteByte(',')
		}
		keyBytes, err := core.MarshalJSON(key)
		if err != nil {
			return nil, err
		}
		valueBytes, err := core.MarshalJSON(p[key])
		if err != nil {
			return nil, err
		}
		buf.Write(keyBytes)
		buf.WriteByte(':')
		buf.Write(valueBytes)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}
