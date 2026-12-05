// Package redact 对应 app/observability/redaction.py：日志脱敏与密钥标识。
package redact

import (
	"crypto/sha256"
	"encoding/hex"
	"hash/fnv"
	"net/url"
	"regexp"
	"strings"
)

var sensitiveHeaders = map[string]bool{
	"authorization": true, "proxy-authorization": true, "x-api-key": true,
	"x-goog-api-key": true, "cookie": true, "set-cookie": true,
}

var sensitiveQueryKeys = map[string]bool{
	"key": true, "api_key": true, "apikey": true, "token": true, "access_token": true, "password": true,
}

var (
	authRe   = regexp.MustCompile(`(?i)((?:Bearer|Basic)\s+)[^\s"'<>]+`)
	secretRe = regexp.MustCompile(`AIza[A-Za-z0-9_-]{30,}|AQ\.[A-Za-z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}`)
	queryRe  = regexp.MustCompile(`(?i)([?&](?:key|api_key|token|password)=)[^&\s]+`)
	// 结尾标记缺失时（日志被截断）匹配到文本末尾，与 Python 的 `|$` 分支保持一致。
	pemRe = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)
)

// RedactLogText 对应 redact_log_text：隐藏凭据、密钥、敏感查询参数与私钥。
func RedactLogText(text string) string {
	text = authRe.ReplaceAllString(text, "${1}[已隐藏]")
	text = secretRe.ReplaceAllString(text, "[密钥已隐藏]")
	text = queryRe.ReplaceAllString(text, "${1}[已隐藏]")
	text = pemRe.ReplaceAllString(text, "[私钥已隐藏]")
	return text
}

// KeyHash 计算跨进程稳定的 24 位显示标识。
func KeyHash(key string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return h.Sum32() & 0xFFFFFF
}

// KeyID 返回 "key#<十进制>"。
func KeyID(key string) string {
	if key == "" {
		return "key#unknown"
	}
	return "key#" + itoa(uint64(KeyHash(key)))
}

// KeyHexID 返回 "key#<6 位十六进制>"。
func KeyHexID(key string) string {
	if key == "" {
		return "key#unknown"
	}
	const digits = "0123456789abcdef"
	v := KeyHash(key)
	buf := make([]byte, 6)
	for i := 5; i >= 0; i-- {
		buf[i] = digits[v&0xF]
		v >>= 4
	}
	return "key#" + string(buf)
}

func itoa(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

// keyStringPattern 在热路径（日志脱敏）上复用，避免每次调用重新编译。
var keyStringPattern = regexp.MustCompile(`AIza[A-Za-z0-9_-]{30,}|AQ\.[A-Za-z0-9_-]{20,}`)

// SanitizeKeyString 把文本中出现的 Google 密钥替换为 key#hex 标识。
func SanitizeKeyString(text string) string {
	return keyStringPattern.ReplaceAllStringFunc(text, func(m string) string { return KeyHexID(m) })
}

// SanitizeHeaders 返回脱敏后的请求头副本。
func SanitizeHeaders(headers map[string]string) map[string]string {
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		if sensitiveHeaders[strings.ToLower(k)] {
			out[k] = "[REDACTED]"
		} else {
			out[k] = v
		}
	}
	return out
}

// SanitizeURL 隐藏 URL 中的敏感查询参数。
func SanitizeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	changed := false
	for k := range q {
		if sensitiveQueryKeys[strings.ToLower(k)] {
			q.Set(k, "[REDACTED]")
			changed = true
		}
	}
	if !changed {
		return raw
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// SHA256Prefix 返回 "sha256:" + 前 24 个十六进制字符（密钥禁用登记的存储键）。
func SHA256Prefix(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])[:24]
}
