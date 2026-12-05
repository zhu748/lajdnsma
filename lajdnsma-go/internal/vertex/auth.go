// 对应 app/vertex/auth.py（API Key 校验）以及 google-auth / google.oauth2
// service_account 的令牌签发路径：RS256 JWT 断言 + token_uri 换取 access_token，
// 并用 50 分钟 TTL 的进程内缓存复用同一 principal 的令牌。

package vertex

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/httpx"
)

const (
	// cloudPlatformScope 对应 from_service_account_* 的 scopes 参数。
	cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"
	// jwtLifetime 对应 google-auth 默认的 3600 秒断言有效期。
	jwtLifetime = time.Hour
	// tokenTTLSeconds 对应 credentials_manager._TOKEN_TTL_SECONDS（50 分钟）。
	tokenTTLSeconds = 50 * 60
	// maxCachedTokens 对应 credentials_manager._MAX_CACHED_TOKENS。
	maxCachedTokens = 512
	// tokenHTTPTimeout 是换取 access_token 的单次请求超时。
	tokenHTTPTimeout = 30 * time.Second
)

// validateAPIKey 对应 auth.validate_api_key → password_matches(candidate, settings.PASSWORD)。
// 任一侧为空都失败（fail closed），并使用常量时间比较。
func validateAPIKey(candidate string) bool {
	expected := config.Get().Password
	if candidate == "" || expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(expected)) == 1
}

// serviceAccountInfo 对应 google.oauth2.service_account 读取的服务账号 JSON 字段。
type serviceAccountInfo struct {
	Type           string `json:"type"`
	ProjectID      string `json:"project_id"`
	PrivateKeyID   string `json:"private_key_id"`
	PrivateKey     string `json:"private_key"`
	ClientEmail    string `json:"client_email"`
	TokenURI       string `json:"token_uri"`
	QuotaProjectID string `json:"quota_project_id"`
}

// jwtHeader 是 RS256 JWT 头部；kid 只在凭证带 private_key_id 时出现。
type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
	Kid string `json:"kid,omitempty"`
}

// jwtClaims 是 google-auth 为服务账号构造的断言载荷（字段顺序与 Python dict 一致）。
type jwtClaims struct {
	Iss   string `json:"iss"`
	Scope string `json:"scope"`
	Aud   string `json:"aud"`
	Exp   int64  `json:"exp"`
	Iat   int64  `json:"iat"`
	Sub   string `json:"sub,omitempty"`
}

// credentialIdentity 对应 credentials_manager.credential_identity 的元组。
type credentialIdentity struct {
	ProjectID    string
	Email        string
	KeyID        string
	TokenURI     string
	Scopes       string
	Subject      string
	QuotaProject string
	Pointer      string
}

// Credential 对应 google.oauth2.service_account.Credentials 的最小等价实现。
type Credential struct {
	ProjectID      string
	ClientEmail    string
	PrivateKeyID   string
	PrivateKeyPEM  string
	TokenURI       string
	QuotaProjectID string
	Scopes         []string
	Source         string

	mu     sync.Mutex
	key    *rsa.PrivateKey
	token  string
	expiry time.Time
}

// privateKey 惰性解析 PEM 私钥并缓存（对应 from_service_account_info 的签名器构造）。
func (c *Credential) privateKey() (*rsa.PrivateKey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.key != nil {
		return c.key, nil
	}
	key, err := parsePrivateKey(c.PrivateKeyPEM)
	if err != nil {
		return nil, err
	}
	c.key = key
	return key, nil
}

// identity 对应 credential_identity(credentials)。
func (c *Credential) identity() credentialIdentity {
	id := credentialIdentity{
		ProjectID:    c.ProjectID,
		Email:        c.ClientEmail,
		KeyID:        c.PrivateKeyID,
		TokenURI:     c.TokenURI,
		Scopes:       strings.Join(c.Scopes, "\x00"),
		QuotaProject: c.QuotaProjectID,
	}
	if id.Email == "" && id.KeyID == "" {
		// Python 用 id(credentials) 兜底，保证不同实例不会被当成同一 principal。
		id.Pointer = fmt.Sprintf("%p", c)
	}
	return id
}

// parsePrivateKey 解析 PEM 私钥，支持 PKCS#8 与 PKCS#1 两种封装。
func parsePrivateKey(pemText string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, fmt.Errorf("private key is not PEM encoded")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rsaKey, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("private key is not RSA")
		}
		return rsaKey, nil
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	return nil, fmt.Errorf("private key is not a valid RSA key")
}

// b64url 对应 JWT 的 base64url（无填充）编码。
func b64url(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }

// signJWT 构造并签名 RS256 断言（对应 google.auth.crypt.RSASigner.sign）。
func (c *Credential) signJWT(now time.Time) (string, error) {
	key, err := c.privateKey()
	if err != nil {
		return "", err
	}
	header := jwtHeader{Alg: "RS256", Typ: "JWT", Kid: c.PrivateKeyID}
	claims := jwtClaims{
		Iss:   c.ClientEmail,
		Scope: cloudPlatformScope,
		Aud:   c.TokenURI,
		Exp:   now.Add(jwtLifetime).Unix(),
		Iat:   now.Unix(),
	}
	headerJSON, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := b64url(headerJSON) + "." + b64url(claimsJSON)
	digest := sha256.Sum256([]byte(signingInput))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + b64url(signature), nil
}

// tokenResponse 是 https://oauth2.googleapis.com/token 的响应体。
type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	ExpiresIn        int64  `json:"expires_in"`
	TokenType        string `json:"token_type"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// exchangeAssertion 用 JWT 断言换取 access_token（grant_type=jwt-bearer）。
func (c *Credential) exchangeAssertion(ctx context.Context, assertion string) (*tokenResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, tokenHTTPTimeout)
	defer cancel()
	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	form.Set("assertion", assertion)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := httpx.Do(ctx, req, tokenHTTPTimeout)
	if err != nil {
		return nil, err
	}
	body, err := httpx.ReadAllLimit(resp, 1<<20)
	if err != nil {
		return nil, err
	}
	parsed := &tokenResponse{}
	if err := json.Unmarshal(body, parsed); err != nil {
		return nil, fmt.Errorf("token response is not JSON (status %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		reason := parsed.Error
		if parsed.ErrorDescription != "" {
			reason = parsed.Error + ": " + parsed.ErrorDescription
		}
		if reason == "" {
			reason = fmt.Sprintf("status %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("%s", reason)
	}
	if parsed.AccessToken == "" {
		return nil, fmt.Errorf("token response has no access_token")
	}
	return parsed, nil
}

// refresh 对应 credentials.refresh(AuthRequest())：签发断言并换取令牌。
func (c *Credential) refresh(ctx context.Context) (string, time.Time, error) {
	assertion, err := c.signJWT(time.Now())
	if err != nil {
		return "", time.Time{}, err
	}
	resp, err := c.exchangeAssertion(ctx, assertion)
	if err != nil {
		return "", time.Time{}, err
	}
	expiry := time.Now().Add(time.Duration(resp.ExpiresIn) * time.Second)
	return resp.AccessToken, expiry, nil
}

// tokenCacheEntry 对应 _TOKEN_CACHE 的 value：(token, valid_until, expiry)。
type tokenCacheEntry struct {
	token      string
	validUntil time.Time
	expiry     time.Time
	hasExpiry  bool
}

var (
	tokenCacheMu    sync.Mutex
	tokenCache      = map[credentialIdentity]*tokenCacheEntry{}
	tokenCacheOrder []credentialIdentity
	// tokenRefreshLocks 对应 _TOKEN_REFRESH_LOCKS（32 条带状锁）。
	tokenRefreshLocks [32]sync.Mutex
)

// identityHash 把 identity 映射到带状锁下标。
func identityHash(id credentialIdentity) uint32 {
	h := fnv.New32a()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s",
		id.ProjectID, id.Email, id.KeyID, id.TokenURI, id.Scopes, id.Subject, id.QuotaProject, id.Pointer)
	return h.Sum32()
}

// clearTokenCache 对应 credentials_manager.clear_token_cache。
func clearTokenCache() {
	tokenCacheMu.Lock()
	defer tokenCacheMu.Unlock()
	tokenCache = map[credentialIdentity]*tokenCacheEntry{}
	tokenCacheOrder = nil
}

// tokenCacheGet 读取缓存并模拟 OrderedDict.move_to_end。
func tokenCacheGet(id credentialIdentity) (*tokenCacheEntry, bool) {
	tokenCacheMu.Lock()
	defer tokenCacheMu.Unlock()
	entry, ok := tokenCache[id]
	if !ok {
		return nil, false
	}
	for i, key := range tokenCacheOrder {
		if key == id {
			tokenCacheOrder = append(append(tokenCacheOrder[:i:i], tokenCacheOrder[i+1:]...), id)
			break
		}
	}
	return entry, true
}

// tokenCachePut 写入缓存，并按 _MAX_CACHED_TOKENS 淘汰最旧条目。
func tokenCachePut(id credentialIdentity, entry *tokenCacheEntry) {
	tokenCacheMu.Lock()
	defer tokenCacheMu.Unlock()
	if _, exists := tokenCache[id]; !exists {
		tokenCacheOrder = append(tokenCacheOrder, id)
	}
	tokenCache[id] = entry
	for len(tokenCacheOrder) > maxCachedTokens {
		oldest := tokenCacheOrder[0]
		tokenCacheOrder = tokenCacheOrder[1:]
		delete(tokenCache, oldest)
	}
}

// refreshAuth 对应 credentials_manager._refresh_auth：只复用同一 principal 的令牌，
// 并在同一并发组内只刷新一次。
func refreshAuth(ctx context.Context, credential *Credential) (string, error) {
	return refreshAuthAfter(ctx, credential, "")
}

// refreshAuthAfter reuses a token refreshed by another request, but never
// returns the token that the upstream just rejected.
func refreshAuthAfter(ctx context.Context, credential *Credential, rejectedToken string) (string, error) {
	if credential == nil {
		return "", nil
	}
	id := credential.identity()
	lock := &tokenRefreshLocks[identityHash(id)%uint32(len(tokenRefreshLocks))]
	lock.Lock()
	defer lock.Unlock()

	if cached, ok := tokenCacheGet(id); ok && cached.token != rejectedToken && time.Now().Before(cached.validUntil) {
		credential.mu.Lock()
		credential.token = cached.token
		if cached.hasExpiry {
			credential.expiry = cached.expiry
		}
		credential.mu.Unlock()
		return cached.token, nil
	}

	token, expiry, err := credential.refresh(ctx)
	if err != nil {
		errorLog(ctx, fmt.Sprintf("GCP 认证令牌刷新失败：%v", err))
		return "", err
	}
	if token == "" {
		return "", nil
	}
	validUntil := time.Now().Add(tokenTTLSeconds * time.Second)
	if !expiry.IsZero() {
		// google-auth 使用朴素 UTC 过期时间；这里统一按绝对时间比较。
		if candidate := expiry.Add(-60 * time.Second); candidate.Before(validUntil) {
			validUntil = candidate
		}
	}
	credential.mu.Lock()
	credential.token = token
	credential.expiry = expiry
	credential.mu.Unlock()
	tokenCachePut(id, &tokenCacheEntry{token: token, validUntil: validUntil, expiry: expiry, hasExpiry: !expiry.IsZero()})
	return token, nil
}
