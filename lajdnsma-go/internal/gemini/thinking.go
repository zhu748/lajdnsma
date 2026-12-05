package gemini

// 对应 app/utils/thinking.py：思考强度覆盖策略（最高思考强度 / 按模型指定等级）。
//
// 覆盖优先级：按模型指定等级（MAX_THINKING_MODEL_LEVELS）> 全局最高档开关（MAX_THINKING）> 请求自带参数（原样透传）。
// resolve_thinking_override 的三态：None → 不覆盖；{} → 不附加任何 thinkingConfig；dict → 强制使用的 thinkingConfig。
// ENABLE_THINKING 是总闸：关闭时一律不干预（sanitize 亦不生效）。

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/logging"
)

// 思考参数家族（对应 _model_family 的返回值；空串表示 Python 的 None）。
const (
	familyLevel       = "level"        // 3.x / 4.x / 新世代（等级制，绝不发送 budget）
	familyBudgetPro   = "budget-pro"   // 2.5 Pro（budget 上限 32768，不可关闭）
	familyBudgetFlash = "budget-flash" // 2.5 Flash / Flash-Lite（budget 上限 24576，0=关闭）
)

var (
	validLevels = []string{"minimal", "low", "medium", "high"}

	// ReasoningEffortBudgets 对应 REASONING_EFFORT_BUDGETS：等级 → 2.5 系列 budget 换算（low≈1024 / medium≈8192 / high=24576）。
	ReasoningEffortBudgets = map[string]int{"low": 1024, "medium": 8192, "high": 24576}

	// offValues / dynamicValues 对应 _OFF_VALUES / _DYNAMIC_VALUES。
	offValues     = []string{"off", "none", "disable", "disabled"}
	dynamicValues = []string{"dynamic", "auto"}

	// budgetLevelTiers 对应 _BUDGET_LEVEL_TIERS：等级制模型上数字 budget 的就近换算区间。
	budgetLevelTiers = []struct {
		threshold int
		level     string
	}{{2048, "low"}, {10240, "medium"}}

	// nonThinkingKeywords 对应 _NON_THINKING_KEYWORDS：命中即静默跳过，不附加任何 thinkingConfig。
	nonThinkingKeywords = []string{
		"-tts", "embedding", "lyria", "transcribe", "deep-research", "antigravity",
		"computer-use", "gemma", "omni", "imagen", "veo",
	}

	majorVersionRe = regexp.MustCompile(`gemini-(\d+)`)
)

// ThinkingBudgetForEffort 对应 _convert_openAI_request 里的 reasoning_effort → thinkingBudget 查表
// （REASONING_EFFORT_BUDGETS[effort.lower()]）；effort 不在表中时 ok=false。
func ThinkingBudgetForEffort(effort string) (int, bool) {
	budget, ok := ReasoningEffortBudgets[strings.ToLower(effort)]
	return budget, ok
}

// majorVersion 对应 _major_version：提取 gemini 主版本号（gemini-3.8-flash → 3）；无版本返回 false。
func majorVersion(modelLower string) (int, bool) {
	m := majorVersionRe.FindStringSubmatch(modelLower)
	if m == nil {
		return 0, false
	}
	n, ok := pyInt(m[1])
	if !ok {
		return 0, false
	}
	return n, true
}

// modelFamily 对应 _model_family：判定模型所属思考参数家族，空串表示不支持思考（静默跳过）。
func modelFamily(modelLower string) string {
	for _, kw := range nonThinkingKeywords {
		if strings.Contains(modelLower, kw) {
			return ""
		}
	}

	if strings.Contains(modelLower, "nano-banana") {
		if strings.Contains(modelLower, "nano-banana-pro") || strings.Contains(modelLower, "nano-banana-2") {
			return familyLevel
		}
		return ""
	}

	if strings.Contains(modelLower, "robotics-er") {
		return familyLevel
	}

	major, ok := majorVersion(modelLower)
	if !ok {
		if strings.HasPrefix(modelLower, "gemini-") && strings.HasSuffix(modelLower, "-latest") {
			return familyLevel
		}
		return ""
	}

	if major >= 3 {
		return familyLevel
	}

	if major == 2 {
		if !strings.Contains(modelLower, "gemini-2.5") || strings.Contains(modelLower, "-image") {
			return ""
		}
		if strings.Contains(modelLower, "-pro") {
			return familyBudgetPro
		}
		return familyBudgetFlash
	}

	return ""
}

// maxThinkingConfig 对应 _max_thinking_config：按模型家族返回「最高档位」thinkingConfig（camelCase）。
func maxThinkingConfig(modelLower string) map[string]any {
	switch modelFamily(modelLower) {
	case familyLevel:
		return map[string]any{"thinkingLevel": "high"}
	case familyBudgetPro:
		return map[string]any{"thinkingBudget": 32768}
	case familyBudgetFlash:
		return map[string]any{"thinkingBudget": 24576}
	}
	return map[string]any{}
}

// levelSpecOnBudgetFamily 对应 _level_spec_on_budget_family：等级制写法应用到 2.5 budget 家族时的换算。
func levelSpecOnBudgetFamily(family, level string) map[string]any {
	if level == "minimal" {
		if family == familyBudgetPro {
			return map[string]any{"thinkingBudget": 128}
		}
		return map[string]any{"thinkingBudget": 0}
	}
	if level == "high" {
		if family == familyBudgetPro {
			return map[string]any{"thinkingBudget": 32768}
		}
		return map[string]any{"thinkingBudget": 24576}
	}
	return map[string]any{"thinkingBudget": ReasoningEffortBudgets[level]}
}

// budgetSpecOnLevelFamily 对应 _budget_spec_on_level_family：数字 budget 应用到等级制（3.x/4.x）家族时的就近换算。
func budgetSpecOnLevelFamily(budget int) map[string]any {
	for _, tier := range budgetLevelTiers {
		if budget <= tier.threshold {
			return map[string]any{"thinkingLevel": tier.level}
		}
	}
	return map[string]any{"thinkingLevel": "high"}
}

// applyOffSpec 对应 _apply_off_spec；ok=false 表示 _INVALID（值被忽略）。
func applyOffSpec(ctx context.Context, family, modelLower string) (map[string]any, bool) {
	switch family {
	case familyBudgetFlash:
		return map[string]any{"thinkingBudget": 0}, true
	case familyBudgetPro:
		logging.Default.Log(ctx, logging.Info, fmt.Sprintf("模型 %s 为 2.5 Pro，思考不可关闭，off/0 已按最低 budget=128 处理", modelLower))
		return map[string]any{"thinkingBudget": 128}, true
	case familyLevel:
		logging.Default.Log(ctx, logging.Info, fmt.Sprintf("模型 %s 为等级制（3.x/4.x），思考不可关闭，off/dynamic 已按模型默认处理", modelLower))
		return map[string]any{}, true
	}
	logging.Default.Log(ctx, logging.Warning, fmt.Sprintf("模型 %s 不支持思考参数，off 已忽略", modelLower))
	return nil, false
}

// applyDynamicSpec 对应 _apply_dynamic_spec；ok=false 表示 _INVALID。
func applyDynamicSpec(ctx context.Context, family, modelLower string, logLevel bool) (map[string]any, bool) {
	switch family {
	case familyBudgetPro, familyBudgetFlash:
		return map[string]any{"thinkingBudget": -1}, true
	case familyLevel:
		if logLevel {
			logging.Default.Log(ctx, logging.Info, fmt.Sprintf("模型 %s 为等级制（3.x/4.x），思考不可关闭，off/dynamic 已按模型默认处理", modelLower))
		}
		return map[string]any{}, true
	}
	return nil, false
}

// specToConfig 对应 _spec_to_config：把用户指定的等级值转换为 thinkingConfig；无效值 ok=false（_INVALID）。
func specToConfig(ctx context.Context, modelLower string, spec any) (map[string]any, bool) {
	family := modelFamily(modelLower)

	if b, ok := spec.(bool); ok {
		logging.Default.Log(ctx, logging.Warning, fmt.Sprintf("思考等级指定值无效（布尔值 %s）：模型 %s", pyRepr(b), modelLower))
		return nil, false
	}

	// isinstance(spec, (int, float)) or (isinstance(spec, str) and spec.strip().lstrip("-").isdigit())
	if _, isNum := pyFloat(spec); isNum {
		budget, ok := pyInt(spec)
		if !ok {
			return nil, false
		}
		return numericSpecToConfig(ctx, family, modelLower, spec, budget)
	}
	if s, ok := spec.(string); ok {
		digits := strings.TrimLeft(strings.TrimSpace(s), "-")
		isDigits := digits != ""
		for _, c := range digits {
			if c < '0' || c > '9' {
				isDigits = false
				break
			}
		}
		if isDigits {
			if budget, ok := pyInt(s); ok {
				return numericSpecToConfig(ctx, family, modelLower, spec, budget)
			}
			return nil, false
		}

		t := strings.ToLower(strings.TrimSpace(s))
		if containsString(offValues, t) {
			return applyOffSpec(ctx, family, modelLower)
		}
		if containsString(dynamicValues, t) {
			return applyDynamicSpec(ctx, family, modelLower, false)
		}
		if containsString(validLevels, t) {
			if family == familyLevel {
				return map[string]any{"thinkingLevel": t}, true
			}
			if family == familyBudgetPro || family == familyBudgetFlash {
				return levelSpecOnBudgetFamily(family, t), true
			}
			logging.Default.Log(ctx, logging.Warning, fmt.Sprintf("模型 %s 不支持思考参数，等级 %s 已忽略", modelLower, pyRepr(t)))
			return nil, false
		}
		logging.Default.Log(ctx, logging.Warning, fmt.Sprintf(
			"思考等级指定值无效：%s（模型 %s），支持 minimal/low/medium/high、off、dynamic 或数字", pyRepr(spec), modelLower))
		return nil, false
	}

	logging.Default.Log(ctx, logging.Warning, fmt.Sprintf("思考等级指定值类型无效：%s（模型 %s）", pyRepr(spec), modelLower))
	return nil, false
}

// numericSpecToConfig 是 _spec_to_config 中数字分支（budget 已经由 int(spec) 得到）。
func numericSpecToConfig(ctx context.Context, family, modelLower string, spec any, budget int) (map[string]any, bool) {
	if family == "" {
		logging.Default.Log(ctx, logging.Warning, fmt.Sprintf("模型 %s 不支持思考参数，指定值 %s 已忽略", modelLower, pyRepr(spec)))
		return nil, false
	}
	if budget == -1 {
		return applyDynamicSpec(ctx, family, modelLower, true)
	}
	if budget == 0 {
		return applyOffSpec(ctx, family, modelLower)
	}
	if family == familyBudgetPro {
		return map[string]any{"thinkingBudget": clampInt(budget, 128, 32768)}, true
	}
	if family == familyBudgetFlash {
		return map[string]any{"thinkingBudget": clampInt(budget, 0, 24576)}, true
	}
	return budgetSpecOnLevelFamily(budget), true
}

// lookupModelSpec 对应 _lookup_model_spec：先精确匹配，再最长前缀匹配（大小写不敏感）；未命中返回 nil。
func lookupModelSpec(levels map[string]any, modelLower string) any {
	if len(levels) == 0 {
		return nil
	}
	normalized := make(map[string]any, len(levels))
	for key, value := range levels {
		k := strings.ToLower(strings.TrimSpace(key))
		if k != "" {
			normalized[k] = value
		}
	}
	if v, ok := normalized[modelLower]; ok {
		return v
	}
	best := ""
	for k := range normalized {
		if strings.HasPrefix(modelLower, k) && len(k) > len(best) {
			best = k
		}
	}
	if best == "" {
		return nil
	}
	return normalized[best]
}

// ThinkingOverride 表示 resolve_thinking_override 的三态结果：
//   - nil            → Python None：无覆盖，按请求原样透传；
//   - Config 为空    → Python {}：生效「不附加任何 thinkingConfig」（走模型默认思考）；
//   - Config 非空    → 强制使用的 thinkingConfig（camelCase，Gemini REST 格式）。
type ThinkingOverride struct {
	Config map[string]any
}

// ResolveThinkingOverrideWithSource 对应 resolve_thinking_override_with_source：返回 (override, source_label)。
func ResolveThinkingOverrideWithSource(ctx context.Context, model string) (*ThinkingOverride, string) {
	settings := config.CurrentGenerationSettings(ctx).Settings
	if !settings.EnableThinking {
		return nil, "总闸关闭"
	}

	modelLower := strings.ToLower(strings.TrimSpace(model))
	if modelLower == "" {
		return nil, ""
	}

	if spec := lookupModelSpec(settings.MaxThinkingModelLevels, modelLower); spec != nil {
		if cfg, ok := specToConfig(ctx, modelLower, spec); ok {
			return &ThinkingOverride{Config: cfg}, "模型指定覆盖"
		}
	}

	if settings.MaxThinking {
		if modelFamily(modelLower) == "" {
			return &ThinkingOverride{Config: map[string]any{}}, "不支持思考"
		}
		return &ThinkingOverride{Config: maxThinkingConfig(modelLower)}, "全局最高档"
	}

	return nil, ""
}

// ResolveThinkingOverride 对应 resolve_thinking_override：计算某模型最终应强制使用的 thinkingConfig。
func ResolveThinkingOverride(ctx context.Context, model string) *ThinkingOverride {
	override, _ := ResolveThinkingOverrideWithSource(ctx, model)
	return override
}

// DetermineThinkingSource 对应 determine_thinking_source：归纳最终发往上游的思考配置决策来源。
func DetermineThinkingSource(ctx context.Context, model string, finalThinkingConfig map[string]any, sanitizedBudget, suffixPolicy bool) string {
	if suffixPolicy {
		return "后缀策略"
	}
	override, overrideSource := ResolveThinkingOverrideWithSource(ctx, model)
	if overrideSource == "总闸关闭" {
		return "总闸关闭"
	}
	if overrideSource == "不支持思考" {
		return "不支持思考"
	}
	if override != nil && overrideSource != "" {
		return overrideSource
	}
	if sanitizedBudget {
		return "等级防呆换算"
	}
	if len(finalThinkingConfig) > 0 {
		return "请求透传"
	}
	if model != "" && modelFamily(strings.ToLower(strings.TrimSpace(model))) == "" {
		return "不支持思考"
	}
	return "模型默认"
}

// camelToSnake 对应 _camel_to_snake：在每个非开头的大写字母前插入 "_" 并转小写。
func camelToSnake(name string) string {
	var b strings.Builder
	for i, r := range name {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte('_')
		}
		b.WriteRune(r)
	}
	return strings.ToLower(b.String())
}

// applyOverrideToConfig 对应 _apply_override_to_config：把覆盖结果写入 container[configKey]。
func applyOverrideToConfig(ctx context.Context, model string, container map[string]any, configKey string, snakeCase bool) {
	override := ResolveThinkingOverride(ctx, model)
	if override == nil {
		return
	}

	if len(override.Config) == 0 {
		delete(container, configKey)
		return
	}

	merged := make(map[string]any, len(override.Config))
	for k, v := range override.Config {
		if snakeCase {
			merged[camelToSnake(k)] = v
		} else {
			merged[k] = v
		}
	}
	existing := core.GetMap(container, configKey)
	if existing != nil && (pyTruthy(existing["includeThoughts"]) || pyTruthy(existing["include_thoughts"])) {
		if snakeCase {
			merged["include_thoughts"] = true
		} else {
			merged["includeThoughts"] = true
		}
	}
	container[configKey] = merged
}

// ApplyThinkingOverride 对应 apply_thinking_override：在最终 Gemini REST payload 上应用思考覆盖（原地修改，camelCase）。
func ApplyThinkingOverride(ctx context.Context, model string, data map[string]any) {
	if data == nil {
		return
	}
	override := ResolveThinkingOverride(ctx, model)
	if override == nil {
		return
	}

	genConfig := core.GetMap(data, "generationConfig")
	if genConfig == nil {
		genConfig = map[string]any{}
	}
	_, hadThinking := genConfig["thinkingConfig"]
	applyOverrideToConfig(ctx, model, genConfig, "thinkingConfig", false)
	if len(override.Config) > 0 || hadThinking {
		data["generationConfig"] = genConfig
	}
}

// SanitizeThinkingForModel 对应 sanitize_thinking_for_model：等级制模型（3.x/4.x）防呆净化，
// thinkingBudget → thinkingLevel。返回 true 表示本次把 thinkingBudget 换算成了 thinkingLevel。
func SanitizeThinkingForModel(ctx context.Context, model string, data map[string]any) bool {
	if !config.CurrentGenerationSettings(ctx).Settings.EnableThinking || data == nil {
		return false
	}

	if modelFamily(strings.ToLower(strings.TrimSpace(model))) != familyLevel {
		return false
	}

	genConfig := core.GetMap(data, "generationConfig")
	if genConfig == nil {
		return false
	}
	tc := core.GetMap(genConfig, "thinkingConfig")
	if tc == nil {
		return false
	}
	budget, hasBudget := tc["thinkingBudget"]
	if !hasBudget {
		return false
	}

	convertedToLevel := false
	delete(tc, "thinkingBudget")
	if f, ok := pyFloat(budget); !ok {
		logging.Default.Log(ctx, logging.Warning, fmt.Sprintf("模型 %s 为等级制，已丢弃非法 thinkingBudget=%s", model, pyRepr(budget)))
	} else if f <= 0 {
		logging.Default.Log(ctx, logging.Info, fmt.Sprintf(
			"模型 %s 为等级制（3.x/4.x），思考不可关闭，thinkingBudget=%d 已按模型默认处理", model, pyIntFromFloat(f)))
	} else if _, hasLevel := tc["thinkingLevel"]; hasLevel {
		logging.Default.Log(ctx, logging.Info, fmt.Sprintf(
			"模型 %s 已显式指定 thinkingLevel=%s，已丢弃兼容性 thinkingBudget=%d", model, pyRepr(tc["thinkingLevel"]), pyIntFromFloat(f)))
	} else {
		converted := budgetSpecOnLevelFamily(pyIntFromFloat(f))
		level, _ := converted["thinkingLevel"].(string)
		for k, v := range converted {
			tc[k] = v
		}
		convertedToLevel = true
		logging.Default.Log(ctx, logging.Info, fmt.Sprintf(
			"模型 %s 为等级制（3.x/4.x），thinkingBudget=%d 已就近换算为 thinkingLevel=%s", model, pyIntFromFloat(f), level))
	}

	if len(tc) == 0 {
		delete(genConfig, "thinkingConfig")
	} else {
		genConfig["thinkingConfig"] = tc
	}
	return convertedToLevel
}

// ApplyThinkingOverrideGenai 对应 apply_thinking_override_genai：在 Vertex（google-genai SDK）generation_config 上应用覆盖（snake_case）。
func ApplyThinkingOverrideGenai(ctx context.Context, model string, generationConfig map[string]any) {
	if generationConfig == nil {
		return
	}
	applyOverrideToConfig(ctx, model, generationConfig, "thinking_config", true)
}

// SanitizeThinkingGenai 对应 sanitize_thinking_genai：对原生 SDK（snake_case）路径做同样的 budget → level 换算。
func SanitizeThinkingGenai(ctx context.Context, model string, generationConfig map[string]any) bool {
	thinking := core.GetMap(generationConfig, "thinking_config")
	if thinking == nil {
		return false
	}
	aliases := map[string]string{
		"thinking_budget":  "thinkingBudget",
		"thinking_level":   "thinkingLevel",
		"include_thoughts": "includeThoughts",
	}
	camel := make(map[string]any, len(thinking))
	for k, v := range thinking {
		if a, ok := aliases[k]; ok {
			camel[a] = v
		} else {
			camel[k] = v
		}
	}
	wire := map[string]any{"generationConfig": map[string]any{"thinkingConfig": camel}}
	converted := SanitizeThinkingForModel(ctx, model, wire)
	normalized := core.GetMap(core.GetMap(wire, "generationConfig"), "thinkingConfig")
	if len(normalized) > 0 {
		snake := make(map[string]any, len(normalized))
		for k, v := range normalized {
			snake[camelToSnake(k)] = v
		}
		generationConfig["thinking_config"] = snake
	} else {
		delete(generationConfig, "thinking_config")
	}
	return converted
}
