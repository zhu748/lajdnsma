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
	switch SafetyMode() {
	case "default":
		return nil, nil
	case "permissive":
		return []SafetySetting{
			{HarmHarassment, BlockNone}, {HarmHateSpeech, BlockNone}, {HarmSexuallyExplicit, BlockNone},
			{HarmDangerousContent, BlockNone}, {HarmCivicIntegrity, BlockOnlyHigh},
		}, []SafetySetting{
			{HarmHarassment, ThresholdOff}, {HarmHateSpeech, ThresholdOff}, {HarmSexuallyExplicit, ThresholdOff},
			{HarmDangerousContent, ThresholdOff}, {HarmCivicIntegrity, BlockOnlyHigh},
		}
	default:
		return blockNoneAll, offAllG2
	}
}
