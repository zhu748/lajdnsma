// 对应 app/vertex/model_names.py：模型名前后缀解析（chat_api 与 models_api 共享）。

package vertex

import "strings"

const (
	// openAIDirectSuffix 对应 OPENAI_DIRECT_SUFFIX。
	openAIDirectSuffix = "-openai"
	// experimentalMarker 对应 EXPERIMENTAL_MARKER。
	experimentalMarker = "-exp-"
	// payPrefix 对应 PAY_PREFIX。
	payPrefix = "[PAY]"
	// expressPrefix 对应 EXPRESS_PREFIX（带尾随空格，便于剥离）。
	expressPrefix = "[EXPRESS] "
)

// supportedFlashVariants 对应 SUPPORTED_FLASH_VARIANTS：
// 支持 -nothinking / -max 后缀的模型白名单。
var supportedFlashVariants = []string{
	"gemini-2.5-flash-preview-04-17",
	"gemini-2.5-flash-preview-05-20",
	"gemini-2.5-pro-preview-06-05",
}

// supportedFlashVariantsStr 对应 "' or '".join(SUPPORTED_FLASH_VARIANTS)。
var supportedFlashVariantsStr = strings.Join(supportedFlashVariants, "' or '")

// ModelRequestFlags 对应 ModelRequestFlags dataclass：
// 请求模型名的解析结果（标志位 + 剥离前后缀的基础模型名）。
type ModelRequestFlags struct {
	IsOpenAIDirectModel   bool
	IsAutoModel           bool
	IsGroundedSearch      bool
	IsEncryptedModel      bool
	IsEncryptedFullModel  bool
	IsNothinkingModel     bool
	IsMaxThinkingModel    bool
	IsExpressModelRequest bool
	BaseModelName         string
}

// ParseModelRequest 对应 parse_model_request：判定全部标志位并剥离已知前缀/后缀。
//
// 剥离顺序：先前缀（[EXPRESS] / [PAY]），再后缀（-openai 组合剥离 / -auto /
// -search / -encrypt-full / -encrypt / -nothinking / -max）。
func ParseModelRequest(model string) ModelRequestFlags {
	isOpenAIDirectModel := false
	if strings.HasSuffix(model, openAIDirectSuffix) {
		tempNameForMarkerCheck := model[:len(model)-len(openAIDirectSuffix)]
		if strings.HasPrefix(tempNameForMarkerCheck, payPrefix) {
			isOpenAIDirectModel = true
		} else if strings.Contains(tempNameForMarkerCheck, experimentalMarker) {
			isOpenAIDirectModel = true
		}
	}

	isAutoModel := strings.HasSuffix(model, "-auto")
	isGroundedSearch := strings.HasSuffix(model, "-search")
	isEncryptedModel := strings.HasSuffix(model, "-encrypt")
	isEncryptedFullModel := strings.HasSuffix(model, "-encrypt-full")
	isNothinkingModel := strings.HasSuffix(model, "-nothinking")
	isMaxThinkingModel := strings.HasSuffix(model, "-max")
	baseModelName := model

	isExpressModelRequest := false
	if strings.HasPrefix(baseModelName, expressPrefix) {
		isExpressModelRequest = true
		baseModelName = baseModelName[len(expressPrefix):]
	}
	if strings.HasPrefix(baseModelName, payPrefix) {
		baseModelName = baseModelName[len(payPrefix):]
	}

	// 后缀剥离（作用于已去前缀的名称）。
	// 注意：-encrypt-full 必须在 -encrypt 之前判定。
	switch {
	case isOpenAIDirectModel:
		baseModelName = baseModelName[:len(baseModelName)-len(openAIDirectSuffix)]
	case isAutoModel:
		baseModelName = baseModelName[:len(baseModelName)-len("-auto")]
	case isGroundedSearch:
		baseModelName = baseModelName[:len(baseModelName)-len("-search")]
	case isEncryptedFullModel:
		baseModelName = baseModelName[:len(baseModelName)-len("-encrypt-full")]
	case isEncryptedModel:
		baseModelName = baseModelName[:len(baseModelName)-len("-encrypt")]
	case isNothinkingModel:
		baseModelName = baseModelName[:len(baseModelName)-len("-nothinking")]
	case isMaxThinkingModel:
		baseModelName = baseModelName[:len(baseModelName)-len("-max")]
	}

	return ModelRequestFlags{
		IsOpenAIDirectModel:   isOpenAIDirectModel,
		IsAutoModel:           isAutoModel,
		IsGroundedSearch:      isGroundedSearch,
		IsEncryptedModel:      isEncryptedModel,
		IsEncryptedFullModel:  isEncryptedFullModel,
		IsNothinkingModel:     isNothinkingModel,
		IsMaxThinkingModel:    isMaxThinkingModel,
		IsExpressModelRequest: isExpressModelRequest,
		BaseModelName:         baseModelName,
	}
}

// validateSpecialVariants 对应 validate_special_variants：
// 校验 -nothinking / -max 后缀的模型白名单，返回错误信息或 nil。
func validateSpecialVariants(model string, flags ModelRequestFlags) error {
	if flags.IsNothinkingModel && !containsString(supportedFlashVariants, flags.BaseModelName) {
		return nativeError("Model '%s' (-nothinking) is only supported for '%s'.", model, supportedFlashVariantsStr)
	}
	if flags.IsMaxThinkingModel && !containsString(supportedFlashVariants, flags.BaseModelName) {
		return nativeError("Model '%s' (-max) is only supported for '%s'.", model, supportedFlashVariantsStr)
	}
	return nil
}

// containsString 对应 Python 的 `in list`。
func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
