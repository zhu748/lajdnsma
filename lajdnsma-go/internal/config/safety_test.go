package config

import (
	"reflect"
	"testing"
)

func safetyList(pairs ...[2]string) []SafetySetting {
	out := make([]SafetySetting, 0, len(pairs))
	for _, pair := range pairs {
		out = append(out, SafetySetting{Category: pair[0], Threshold: pair[1]})
	}
	return out
}

func TestSafetyMode(t *testing.T) {
	tests := []struct {
		name string
		env  string
		set  bool
		want string
	}{
		{name: "unset", set: false, want: "default"},
		{name: "empty", env: "", set: true, want: "default"},
		{name: "blank", env: "   ", set: true, want: "default"},
		{name: "lowercase", env: "permissive", set: true, want: "permissive"},
		{name: "uppercase", env: "OFF_ALL", set: true, want: "off_all"},
		{name: "padded mixed case", env: "  Permissive\t", set: true, want: "permissive"},
		{name: "unknown passthrough", env: "Strict", set: true, want: "strict"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetEnv(t, "SAFETY_MODE")
			if tt.set {
				t.Setenv("SAFETY_MODE", tt.env)
			}
			if got := SafetyMode(); got != tt.want {
				t.Fatalf("SafetyMode() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSafetySettings(t *testing.T) {
	permissiveStandard := safetyList(
		[2]string{HarmHarassment, BlockNone},
		[2]string{HarmHateSpeech, BlockNone},
		[2]string{HarmSexuallyExplicit, BlockNone},
		[2]string{HarmDangerousContent, BlockNone},
		[2]string{HarmCivicIntegrity, BlockOnlyHigh},
	)
	permissiveG2 := safetyList(
		[2]string{HarmHarassment, ThresholdOff},
		[2]string{HarmHateSpeech, ThresholdOff},
		[2]string{HarmSexuallyExplicit, ThresholdOff},
		[2]string{HarmDangerousContent, ThresholdOff},
		[2]string{HarmCivicIntegrity, BlockOnlyHigh},
	)
	offStandard := safetyList(
		[2]string{HarmHarassment, BlockNone},
		[2]string{HarmHateSpeech, BlockNone},
		[2]string{HarmSexuallyExplicit, BlockNone},
		[2]string{HarmDangerousContent, BlockNone},
		[2]string{HarmCivicIntegrity, BlockNone},
	)
	offG2 := safetyList(
		[2]string{HarmHarassment, ThresholdOff},
		[2]string{HarmHateSpeech, ThresholdOff},
		[2]string{HarmSexuallyExplicit, ThresholdOff},
		[2]string{HarmDangerousContent, ThresholdOff},
		[2]string{HarmCivicIntegrity, ThresholdOff},
	)

	tests := []struct {
		name         string
		mode         string
		wantStandard []SafetySetting
		wantG2       []SafetySetting
	}{
		{name: "default sends nothing", mode: "default"},
		{name: "empty means default", mode: ""},
		{name: "permissive", mode: "permissive", wantStandard: permissiveStandard, wantG2: permissiveG2},
		{name: "permissive padded uppercase", mode: "  PERMISSIVE ", wantStandard: permissiveStandard, wantG2: permissiveG2},
		{name: "off_all", mode: "off_all", wantStandard: offStandard, wantG2: offG2},
		{name: "unknown falls back to off_all", mode: "strict", wantStandard: offStandard, wantG2: offG2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SAFETY_MODE", tt.mode)
			standard, g2 := SafetySettings()
			if !reflect.DeepEqual(standard, tt.wantStandard) {
				t.Errorf("standard = %#v, want %#v", standard, tt.wantStandard)
			}
			if !reflect.DeepEqual(g2, tt.wantG2) {
				t.Errorf("g2 = %#v, want %#v", g2, tt.wantG2)
			}
		})
	}
}

// TestSafetySettingsDefaultReturnsNil 单独确认 default 模式返回 nil 而非空切片，
// 因为上游序列化时 nil 会整体省略 safetySettings 字段。
func TestSafetySettingsDefaultReturnsNil(t *testing.T) {
	unsetEnv(t, "SAFETY_MODE")
	standard, g2 := SafetySettings()
	if standard != nil || g2 != nil {
		t.Fatalf("default 模式应返回 nil, nil，实际 %#v, %#v", standard, g2)
	}
}

func TestSafetyConstants(t *testing.T) {
	cases := map[string]string{
		HarmHarassment:       "HARM_CATEGORY_HARASSMENT",
		HarmHateSpeech:       "HARM_CATEGORY_HATE_SPEECH",
		HarmSexuallyExplicit: "HARM_CATEGORY_SEXUALLY_EXPLICIT",
		HarmDangerousContent: "HARM_CATEGORY_DANGEROUS_CONTENT",
		HarmCivicIntegrity:   "HARM_CATEGORY_CIVIC_INTEGRITY",
		BlockNone:            "BLOCK_NONE",
		BlockOnlyHigh:        "BLOCK_ONLY_HIGH",
		ThresholdOff:         "OFF",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("常量值 = %q, want %q", got, want)
		}
	}
}
