// 对应 app/vertex/auth.py（API Key 校验）以及 google-auth / google.oauth2
// service_account 的令牌签发路径：RS256 JWT 断言 + token_uri 换取 access_token，
// 并用 50 分钟 TTL 的进程内缓存复用同一 principal 的令牌。

package vertex

import (
	"container/list"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"lajdnsma-go/internal/auth"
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
	return auth.PasswordMatches(candidate, config.Get().Password)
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
	PrivateKey   [sha256.Size]byte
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

	mu           sync.Mutex
	key          *rsa.PrivateKey
	identityOnce sync.Once
	identityData credentialIdentity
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
	if c == nil {
		return credentialIdentity{}
	}
	c.identityOnce.Do(func() {
		c.identityData = credentialIdentity{
			ProjectID:    c.ProjectID,
			Email:        c.ClientEmail,
			KeyID:        c.PrivateKeyID,
			TokenURI:     c.TokenURI,
			Scopes:       strings.Join(c.Scopes, "\x00"),
			QuotaProject: c.QuotaProjectID,
			PrivateKey:   sha256.Sum256([]byte(c.PrivateKeyPEM)),
		}
		if c.identityData.Email == "" && c.identityData.KeyID == "" {
			c.identityData.Pointer = fmt.Sprintf("%p", c)
		}
	})
	return c.identityData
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

type tokenCacheEntry struct {
	identity   credentialIdentity
	token      string
	validUntil time.Time
}

var tokenCache = struct {
	sync.Mutex
	entries map[credentialIdentity]*list.Element
	order   list.List
	pending map[credentialIdentity]chan struct{}
}{
	entries: make(map[credentialIdentity]*list.Element),
	pending: make(map[credentialIdentity]chan struct{}),
}

func clearTokenCache() {
	tokenCache.Lock()
	defer tokenCache.Unlock()
	clear(tokenCache.entries)
	tokenCache.order.Init()
	for _, done := range tokenCache.pending {
		close(done)
	}
	clear(tokenCache.pending)
}

// refreshAuth reuses the service account's current token.
func refreshAuth(ctx context.Context, credential *Credential) (string, error) {
	return refreshAuthAfter(ctx, credential, "")
}

// refreshAuthAfter reuses a token refreshed by another request, but never
// returns a cached token that the upstream just rejected.
func refreshAuthAfter(ctx context.Context, credential *Credential, rejectedToken string) (string, error) {
	if credential == nil {
		return "", nil
	}
	id := credential.identity()
	for ctx.Err() == nil {
		tokenCache.Lock()
		if element := tokenCache.entries[id]; element != nil {
			entry := element.Value.(tokenCacheEntry)
			if entry.token != rejectedToken && time.Now().Before(entry.validUntil) {
				tokenCache.order.MoveToBack(element)
				tokenCache.Unlock()
				return entry.token, nil
			}
			delete(tokenCache.entries, id)
			tokenCache.order.Remove(element)
		}
		if done := tokenCache.pending[id]; done != nil {
			tokenCache.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}

		done := make(chan struct{})
		tokenCache.pending[id] = done
		tokenCache.Unlock()

		return exchangeVertexToken(ctx, credential, id, done)
	}
	return "", ctx.Err()
}

func exchangeVertexToken(ctx context.Context, credential *Credential, id credentialIdentity, done chan struct{}) (token string, err error) {
	var expiry time.Time
	defer func() { finishTokenRefresh(id, done, token, expiry) }()
	token, expiry, err = credential.refresh(ctx)
	if err != nil && ctx.Err() == nil {
		errorLog(ctx, fmt.Sprintf("GCP 认证令牌刷新失败：%v", err))
	}
	return token, err
}

func finishTokenRefresh(id credentialIdentity, done chan struct{}, token string, expiry time.Time) {
	tokenCache.Lock()
	defer tokenCache.Unlock()
	if tokenCache.pending[id] != done {
		// The token cache was reset while this exchange was in flight.
		return
	}
	delete(tokenCache.pending, id)
	close(done)
	if token == "" {
		return
	}

	validUntil := time.Now().Add(tokenTTLSeconds * time.Second)
	if !expiry.IsZero() {
		if candidate := expiry.Add(-time.Minute); candidate.Before(validUntil) {
			validUntil = candidate
		}
	}
	entry := tokenCacheEntry{identity: id, token: token, validUntil: validUntil}
	if element := tokenCache.entries[id]; element != nil {
		element.Value = entry
		tokenCache.order.MoveToBack(element)
	} else {
		tokenCache.entries[id] = tokenCache.order.PushBack(entry)
		if tokenCache.order.Len() > maxCachedTokens {
			oldest := tokenCache.order.Front()
			delete(tokenCache.entries, oldest.Value.(tokenCacheEntry).identity)
			tokenCache.order.Remove(oldest)
		}
	}
}
