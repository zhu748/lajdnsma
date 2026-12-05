package redact

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
)

const (
	// googleKey 是形如真实 Google API Key 的 39 字符样本（AIza + 35 字符）。
	googleKey = "AIzaSyA1234567890abcdefghijklmnopqrstuv"
	// aqKey 是形如真实 Gemini Express 密钥的样本（AQ. + 24 字符）。
	aqKey = "AQ.Ab8RN6JkLmNoPqRsTuVwXyZ"
	// pemKey 是带结尾标记的 RSA 私钥样本。
	pemKey = "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA1234\nabcdef\n-----END RSA PRIVATE KEY-----"
)

func TestRedactLogText(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "bearer token",
			in:   "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.signature",
			want: "Authorization: Bearer [已隐藏]",
		},
		{
			name: "lowercase bearer",
			in:   "authorization: bearer abc123",
			want: "authorization: bearer [已隐藏]",
		},
		{
			name: "basic auth",
			in:   "Authorization: Basic dXNlcjpwYXNz",
			want: "Authorization: Basic [已隐藏]",
		},
		{
			name: "bearer stops at quote",
			in:   `header="Bearer abcdef"`,
			want: `header="Bearer [已隐藏]"`,
		},
		{
			name: "google api key",
			in:   "upstream rejected key " + googleKey + " for model",
			want: "upstream rejected key [密钥已隐藏] for model",
		},
		{
			name: "gemini express key",
			in:   "key=" + aqKey,
			want: "key=[密钥已隐藏]",
		},
		{
			name: "github classic token",
			in:   "token ghp_1234567890abcdefghijklmnopqrstuvwxyz ok",
			want: "token [密钥已隐藏] ok",
		},
		{
			name: "github fine grained token",
			in:   "github_pat_11ABCDEFG0123456789abcdefghijk ok",
			want: "[密钥已隐藏] ok",
		},
		{
			name: "query key",
			in:   "GET https://example.com/v1?key=SECRET123&alt=sse",
			want: "GET https://example.com/v1?key=[已隐藏]&alt=sse",
		},
		{
			name: "query api_key",
			in:   "https://example.com/v1?api_key=SECRET&x=1",
			want: "https://example.com/v1?api_key=[已隐藏]&x=1",
		},
		{
			name: "query token",
			in:   "https://example.com/cb?token=SECRET",
			want: "https://example.com/cb?token=[已隐藏]",
		},
		{
			name: "query password",
			in:   "https://example.com/?password=hunter2",
			want: "https://example.com/?password=[已隐藏]",
		},
		{
			name: "query is case insensitive",
			in:   "https://example.com/?KEY=SECRET",
			want: "https://example.com/?KEY=[已隐藏]",
		},
		{
			name: "google key in query is fully hidden",
			in:   "https://example.com/?key=" + googleKey,
			want: "https://example.com/?key=[已隐藏]",
		},
		{
			name: "rsa private key",
			in:   "before " + pemKey + " after",
			want: "before [私钥已隐藏] after",
		},
		{
			name: "private key without RSA marker",
			in:   "-----BEGIN PRIVATE KEY-----\nMIIBVQ\n-----END PRIVATE KEY-----",
			want: "[私钥已隐藏]",
		},
		{
			name: "multiple secrets",
			in:   "Bearer abc and " + googleKey + " and ?key=xyz",
			want: "Bearer [已隐藏] and [密钥已隐藏] and ?key=[已隐藏]",
		},
		{
			name: "plain text untouched",
			in:   "nothing to hide here",
			want: "nothing to hide here",
		},
		{
			name: "empty text",
			in:   "",
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RedactLogText(tt.in); got != tt.want {
				t.Fatalf("RedactLogText(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestRedactLogTextUnterminatedPrivateKey 覆盖 Python 用 `|$` 分支处理的场景：
// 私钥被截断、没有 END 行时也必须脱敏到文本末尾。
func TestRedactLogTextUnterminatedPrivateKey(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "truncated rsa key",
			in:   "before -----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA1234\nafter",
			want: "before [私钥已隐藏]",
		},
		{
			name: "key marker at end of text",
			in:   "-----BEGIN PRIVATE KEY-----",
			want: "[私钥已隐藏]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RedactLogText(tt.in); got != tt.want {
				t.Fatalf("RedactLogText(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestRedactLogTextKeepsOtherPrivateKeyFormats(t *testing.T) {
	// [A-Z ]* 允许 EC / OPENSSH / ENCRYPTED 等标记，比 Python 的 (?:RSA )? 更宽。
	tests := []struct {
		name string
		in   string
	}{
		{name: "ec", in: "-----BEGIN EC PRIVATE KEY-----\nMHcCAQEE\n-----END EC PRIVATE KEY-----"},
		{name: "openssh", in: "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXk\n-----END OPENSSH PRIVATE KEY-----"},
		{name: "encrypted", in: "-----BEGIN ENCRYPTED PRIVATE KEY-----\nMIIF\n-----END ENCRYPTED PRIVATE KEY-----"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := RedactLogText(tt.in)
			if got != "[私钥已隐藏]" {
				t.Fatalf("RedactLogText(%q) = %q", tt.in, got)
			}
		})
	}
}

func TestKeyID(t *testing.T) {
	tests := []struct {
		name string
		key  string
		want string
	}{
		{name: "abc", key: "abc", want: "key#4712715"},
		{name: "test-key", key: "test-key", want: "key#9958279"},
		{name: "sk style", key: "sk-1234-abcd", want: "key#3736065"},
		{name: "key-a", key: "key-a", want: "key#14674102"},
		{name: "empty", key: "", want: "key#unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := KeyID(tt.key); got != tt.want {
				t.Fatalf("KeyID(%q) = %q, want %q", tt.key, got, tt.want)
			}
		})
	}
}

func TestKeyHexID(t *testing.T) {
	tests := []struct {
		name string
		key  string
		want string
	}{
		{name: "abc", key: "abc", want: "key#47e90b"},
		{name: "test-key", key: "test-key", want: "key#97f387"},
		{name: "sk style", key: "sk-1234-abcd", want: "key#390201"},
		{name: "key-a", key: "key-a", want: "key#dfe8b6"},
		{name: "leading zero padding", key: "zero-20", want: "key#0a3388"},
		{name: "empty", key: "", want: "key#unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := KeyHexID(tt.key); got != tt.want {
				t.Fatalf("KeyHexID(%q) = %q, want %q", tt.key, got, tt.want)
			}
		})
	}
}

func TestKeyIDFormats(t *testing.T) {
	decimalRe := regexp.MustCompile(`^key#[0-9]+$`)
	hexRe := regexp.MustCompile(`^key#[0-9a-f]{6}$`)
	keys := []string{"a", "abc", "test-key", "sk-1234-abcd", "AIzaSyA1234567890abcdefghijklmnopqrstuv", strings.Repeat("x", 64)}
	for _, key := range keys {
		decimal := KeyID(key)
		if !decimalRe.MatchString(decimal) {
			t.Errorf("KeyID(%q) = %q 不符合 key#<十进制>", key, decimal)
		}
		hexID := KeyHexID(key)
		if !hexRe.MatchString(hexID) {
			t.Errorf("KeyHexID(%q) = %q 不符合 key#<6 位十六进制>", key, hexID)
		}
		// 两个标识必须来自同一个 24-bit 哈希。
		var value uint32
		for _, c := range hexID[len("key#"):] {
			value <<= 4
			switch {
			case c >= '0' && c <= '9':
				value |= uint32(c - '0')
			case c >= 'a' && c <= 'f':
				value |= uint32(c-'a') + 10
			default:
				t.Fatalf("KeyHexID(%q) 含非法字符 %q", key, c)
			}
		}
		if got := "key#" + itoa(uint64(value)); got != decimal {
			t.Errorf("KeyHexID/KeyID 不一致: %q vs %q", hexID, decimal)
		}
	}
}

func TestKeyHashRange(t *testing.T) {
	for _, key := range []string{"", "a", "abc", "some-longer-key-value", strings.Repeat("z", 128)} {
		if h := KeyHash(key); h >= 1<<24 {
			t.Errorf("KeyHash(%q) = %d 超出 24 位范围", key, h)
		}
	}
	// FNV-1a 与进程无关，同一输入必须稳定。
	if KeyHash("abc") != KeyHash("abc") {
		t.Fatal("KeyHash 对同一输入不稳定")
	}
	if KeyHash("abc") == KeyHash("abd") {
		t.Fatal("KeyHash 对不同输入产生了相同值（概率极低，需检查实现）")
	}
}

func TestSanitizeKeyString(t *testing.T) {
	shortKey := "AIza" + strings.Repeat("a", 20) // 不足 30 个后续字符，不匹配
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "google key",
			in:   "API key not valid: " + googleKey,
			want: "API key not valid: " + KeyHexID(googleKey),
		},
		{
			name: "gemini express key",
			in:   "invalid " + aqKey + " (AQ.)",
			want: "invalid " + KeyHexID(aqKey) + " (AQ.)",
		},
		{
			name: "multiple keys",
			in:   googleKey + " and " + aqKey,
			want: KeyHexID(googleKey) + " and " + KeyHexID(aqKey),
		},
		{
			name: "short key untouched",
			in:   "prefix " + shortKey + " suffix",
			want: "prefix " + shortKey + " suffix",
		},
		{
			name: "no key",
			in:   "plain error message",
			want: "plain error message",
		},
		{
			name: "empty",
			in:   "",
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SanitizeKeyString(tt.in)
			if got != tt.want {
				t.Fatalf("SanitizeKeyString(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if strings.Contains(got, googleKey) || strings.Contains(got, aqKey) {
				t.Fatalf("SanitizeKeyString 泄露了完整密钥: %q", got)
			}
		})
	}
}

func TestSanitizeHeaders(t *testing.T) {
	sensitive := []string{
		"authorization", "Authorization", "AUTHORIZATION",
		"proxy-authorization", "x-api-key", "X-Api-Key",
		"x-goog-api-key", "X-Goog-Api-Key", "cookie", "Cookie", "set-cookie",
	}
	for _, header := range sensitive {
		t.Run("sensitive/"+header, func(t *testing.T) {
			got := SanitizeHeaders(map[string]string{header: "secret-value"})
			if len(got) != 1 {
				t.Fatalf("SanitizeHeaders 返回 %d 项", len(got))
			}
			if got[header] != "[REDACTED]" {
				t.Fatalf("%s = %q, want [REDACTED]", header, got[header])
			}
		})
	}

	headers := map[string]string{
		"Authorization":     "Bearer secret",
		"Content-Type":      "application/json",
		"User-Agent":        "lajdnsma/1.0",
		"Accept":            "text/event-stream",
		"X-Request-Id":      "abc-123",
		"x-goog-api-client": "gl-go/1.24",
	}
	got := SanitizeHeaders(headers)
	if got["Authorization"] != "[REDACTED]" {
		t.Errorf("Authorization = %q", got["Authorization"])
	}
	for key, want := range map[string]string{
		"Content-Type":      "application/json",
		"User-Agent":        "lajdnsma/1.0",
		"Accept":            "text/event-stream",
		"X-Request-Id":      "abc-123",
		"x-goog-api-client": "gl-go/1.24",
	} {
		if got[key] != want {
			t.Errorf("%s = %q, want %q", key, got[key], want)
		}
	}
	if headers["Authorization"] != "Bearer secret" {
		t.Error("SanitizeHeaders 修改了入参 map")
	}
	if len(SanitizeHeaders(nil)) != 0 {
		t.Error("SanitizeHeaders(nil) 应返回空 map")
	}
	if len(SanitizeHeaders(map[string]string{})) != 0 {
		t.Error("SanitizeHeaders(空 map) 应返回空 map")
	}
}

func TestSanitizeURL(t *testing.T) {
	tests := []struct {
		name         string
		in           string
		wantRaw      string // 非空表示要求完全不变的返回
		wantQueries  map[string]string
		wantPath     string
		wantFragment string
	}{
		{
			name:        "key and alt",
			in:          "https://example.com/v1/models?key=SECRET123&alt=sse",
			wantQueries: map[string]string{"key": "[REDACTED]", "alt": "sse"},
			wantPath:    "/v1/models",
		},
		{
			name:        "all sensitive keys",
			in:          "https://example.com/cb?api_key=a&apikey=b&token=c&access_token=d&password=e&model=m",
			wantQueries: map[string]string{"api_key": "[REDACTED]", "apikey": "[REDACTED]", "token": "[REDACTED]", "access_token": "[REDACTED]", "password": "[REDACTED]", "model": "m"},
			wantPath:    "/cb",
		},
		{
			name:        "uppercase key",
			in:          "https://example.com/x?KEY=SECRET&Model=m",
			wantQueries: map[string]string{"KEY": "[REDACTED]", "Model": "m"},
			wantPath:    "/x",
		},
		{
			name:         "fragment preserved",
			in:           "https://example.com/p?key=k#section",
			wantQueries:  map[string]string{"key": "[REDACTED]"},
			wantPath:     "/p",
			wantFragment: "section",
		},
		{
			name:    "nothing sensitive returns input verbatim",
			in:      "https://example.com/v1?alt=sse&model=gemini-2.5-pro",
			wantRaw: "https://example.com/v1?alt=sse&model=gemini-2.5-pro",
		},
		{
			name:    "no query returns input verbatim",
			in:      "https://example.com/v1/models",
			wantRaw: "https://example.com/v1/models",
		},
		{
			name:    "invalid url returns input verbatim",
			in:      "http://\x7f/bad?key=secret",
			wantRaw: "http://\x7f/bad?key=secret",
		},
		{
			name:    "empty string",
			in:      "",
			wantRaw: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SanitizeURL(tt.in)
			if tt.wantRaw != "" || tt.in == "" {
				if got != tt.wantRaw {
					t.Fatalf("SanitizeURL(%q) = %q, want 原样返回 %q", tt.in, got, tt.wantRaw)
				}
				return
			}
			parsed, err := url.Parse(got)
			if err != nil {
				t.Fatalf("SanitizeURL(%q) 返回无法解析的 URL %q: %v", tt.in, got, err)
			}
			if parsed.Path != tt.wantPath {
				t.Errorf("path = %q, want %q", parsed.Path, tt.wantPath)
			}
			if parsed.Fragment != tt.wantFragment {
				t.Errorf("fragment = %q, want %q", parsed.Fragment, tt.wantFragment)
			}
			queries := parsed.Query()
			for key, want := range tt.wantQueries {
				if queries.Get(key) != want {
					t.Errorf("query %q = %q, want %q（完整 URL: %q）", key, queries.Get(key), want, got)
				}
			}
			if strings.Contains(got, "SECRET") || strings.Contains(got, "hunter2") {
				t.Errorf("SanitizeURL 泄露了敏感值: %q", got)
			}
		})
	}
}

func TestSHA256Prefix(t *testing.T) {
	tests := []struct {
		name string
		key  string
		want string
	}{
		{name: "empty", key: "", want: "sha256:e3b0c44298fc1c149afbf4c8"},
		{name: "abc", key: "abc", want: "sha256:ba7816bf8f01cfea414140de"},
		{name: "google key", key: googleKey, want: SHA256Prefix("AIzaSyA1234567890abcdefghijklmnopqrstuv")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SHA256Prefix(tt.key)
			if got != tt.want {
				t.Fatalf("SHA256Prefix(%q) = %q, want %q", tt.key, got, tt.want)
			}
		})
	}

	formatRe := regexp.MustCompile(`^sha256:[0-9a-f]{24}$`)
	for _, key := range []string{"", "a", googleKey, aqKey, strings.Repeat("k", 100)} {
		got := SHA256Prefix(key)
		if !formatRe.MatchString(got) {
			t.Errorf("SHA256Prefix(%q) = %q 不符合 sha256:+24 位十六进制", key, got)
		}
		if len(got) != len("sha256:")+24 {
			t.Errorf("SHA256Prefix(%q) 长度 = %d", key, len(got))
		}
	}
	if SHA256Prefix("a") == SHA256Prefix("b") {
		t.Fatal("不同密钥产生了相同前缀")
	}
	if SHA256Prefix("abc") != SHA256Prefix("abc") {
		t.Fatal("SHA256Prefix 对同一输入不稳定")
	}
}
