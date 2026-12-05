package config

import (
	"os"
	"strings"
)

// 对应 app/config/safety.py：SAFETY_MODE=default 时不向上游发送 safetySettings。

type SafetySetting struct {
	Category  string `json:"category"`
	Threshold string `json:"threshold"`
}

const (
	HarmHarassment       = "HARM_CATEGORY_HARASSMENT"
	HarmHateSpeech       = "HARM_CATEGORY_HATE_SPEECH"
	HarmSexuallyExplicit = "HARM_CATEGORY_SEXUALLY_EXPLICIT"
	HarmDangerousContent = "HARM_CATEGORY_DANGEROUS_CONTENT"
	HarmCivicIntegrity   = "HARM_CATEGORY_CIVIC_INTEGRITY"

	BlockNone     = "BLOCK_NONE"
	BlockOnlyHigh = "BLOCK_ONLY_HIGH"
	ThresholdOff  = "OFF"
)

func SafetyMode() string {
	m := strings.ToLower(strings.TrimSpace(os.Getenv("SAFETY_MODE")))
	if m == "" {
		return "default"
	}
	return m
}

var blockNoneAll = []SafetySetting{
	{HarmHarassment, BlockNone}, {HarmHateSpeech, BlockNone}, {HarmSexuallyExplicit, BlockNone},
	{HarmDangerousContent, BlockNone}, {HarmCivicIntegrity, BlockNone},
}

var offAllG2 = []SafetySetting{
	{HarmHarassment, ThresholdOff}, {HarmHateSpeech, ThresholdOff}, {HarmSexuallyExplicit, ThresholdOff},
	{HarmDangerousContent, ThresholdOff}, {HarmCivicIntegrity, ThresholdOff},
}

// SafetySettings 返回 (标准模型设置, G2 模型设置)；default 模式下均为 nil。
func SafetySettings() (standard, g2 []SafetySetting) {
	return SafetySettingsForMode(SafetyMode())
}

func SafetySettingsForMode(mode string) (standard, g2 []SafetySetting) {
	switch mode {
	case "default":
		return nil, nil
	case "permissive":
		// 每个元素独占一行：不同版本的 gofmt 对“多行元素写在同一行”的缩进规则不同，
		// 保持 Go 1.24 与较新版本的 gofmt 输出一致。
		standard := []SafetySetting{
			{Category: HarmHarassment, Threshold: BlockNone},
			{Category: HarmHateSpeech, Threshold: BlockNone},
			{Category: HarmSexuallyExplicit, Threshold: BlockNone},
			{Category: HarmDangerousContent, Threshold: BlockNone},
			{Category: HarmCivicIntegrity, Threshold: BlockOnlyHigh},
		}
		g2 := []SafetySetting{
			{Category: HarmHarassment, Threshold: ThresholdOff},
			{Category: HarmHateSpeech, Threshold: ThresholdOff},
			{Category: HarmSexuallyExplicit, Threshold: ThresholdOff},
			{Category: HarmDangerousContent, Threshold: ThresholdOff},
			{Category: HarmCivicIntegrity, Threshold: BlockOnlyHigh},
		}
		return standard, g2
	default:
		return blockNoneAll, offAllG2
	}
}
