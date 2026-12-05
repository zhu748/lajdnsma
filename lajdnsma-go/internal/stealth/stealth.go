// Package stealth 对应 app/utils/stealth.py：上游请求头、随机 ID、退避。
package stealth

import (
	"crypto/rand"
	"math"
	"math/big"
	"os"
)

// ClientID 与 Python 版（google-genai 1.52.0 + Python 3.12）发出的身份一致，
// 可通过 GOOGLE_CLIENT_ID 环境变量覆盖。
const defaultClientID = "google-genai-sdk/1.52.0 gl-python/3.12"

const (
	oaChars     = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	lowerDigits = "abcdefghijklmnopqrstuvwxyz0123456789"
)

// ClientID 返回稳定的 SDK 兼容身份（不随密钥变化）。
func ClientID() string {
	if v := os.Getenv("GOOGLE_CLIENT_ID"); v != "" {
		return v
	}
	return defaultClientID
}

func buildHeaders(accept string, contentType string) map[string]string {
	ua := ClientID()
	h := map[string]string{
		"User-Agent":        ua,
		"x-goog-api-client": ua,
		"Accept":            accept,
		"Accept-Encoding":   "gzip, deflate",
	}
	if contentType != "" {
		h["Content-Type"] = contentType
	}
	return h
}

// GeminiHeaders 对应 build_gemini_headers。
func GeminiHeaders(streaming bool) map[string]string {
	accept := "application/json"
	if streaming {
		accept = "text/event-stream"
	}
	return buildHeaders(accept, "application/json")
}

// OpenAICompatHeaders 对应 build_openai_compat_headers（与 Gemini 相同）。
func OpenAICompatHeaders(streaming bool) map[string]string { return GeminiHeaders(streaming) }

// EmbeddingHeaders 对应 build_embedding_headers。
func EmbeddingHeaders() map[string]string { return GeminiHeaders(false) }

// KeyProbeHeaders 对应 build_key_probe_headers（无 Content-Type）。
func KeyProbeHeaders() map[string]string { return buildHeaders("application/json", "") }

func randStr(n int, charset string) string {
	out := make([]byte, n)
	max := big.NewInt(int64(len(charset)))
	for i := range out {
		v, err := rand.Int(rand.Reader, max)
		if err != nil {
			// crypto/rand 失败极罕见；退化为非加密随机，保证流程不中断。
			out[i] = charset[int(math.Mod(float64(os.Getpid()*31+i*7919+n), float64(len(charset))))]
			continue
		}
		out[i] = charset[v.Int64()]
	}
	return string(out)
}

func GenOpenAIChunkID() string               { return "chatcmpl-" + randStr(29, oaChars) }
func GenOpenAIToolCallID(name string) string { return "call_" + randStr(24, lowerDigits) }
func GenOpenAIResponseID() string            { return "resp_" + randStr(30, oaChars) }
func GenOpenAIMessageID() string             { return "msg_" + randStr(28, oaChars) }
func GenAnthropicMessageID() string          { return "msg_01" + randStr(24, oaChars) }
func GenAnthropicToolUseID() string          { return "toolu_01" + randStr(24, oaChars) }
func GenResponsesFunctionCallID() string     { return "fc_" + randStr(24, oaChars) }
func GenResponsesReasoningID() string        { return "rs_" + randStr(30, oaChars) }
func GenGeminiResponseID() string            { return randStr(24, oaChars) }

// FullJitterBackoff 对应 full_jitter_backoff：[0, min(base*2^attempt, cap)) 均匀分布。
func FullJitterBackoff(attempt int, base, cap float64) float64 {
	if attempt < 0 {
		attempt = 0
	}
	maxVal := base * math.Pow(2, float64(attempt))
	if maxVal > cap {
		maxVal = cap
	}
	if maxVal <= 0 {
		return 0
	}
	v, err := rand.Int(rand.Reader, big.NewInt(1<<53))
	if err != nil {
		return maxVal / 2
	}
	return (float64(v.Int64()) / float64(1<<53)) * maxVal
}
