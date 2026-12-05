// deploy_test.go 覆盖 app/utils/deploy_info.py 的缓存、token 优先级与
// GitHub 错误映射（用 httptest 冒充 GitHub API）。
package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"lajdnsma-go/internal/config"
)

// githubStub 是可控的 GitHub API 假服务。
type githubStub struct {
	mu       sync.Mutex
	requests []*http.Request
	handler  func(w http.ResponseWriter, r *http.Request)
}

func (s *githubStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r.Clone(context.Background()))
	count := len(s.requests)
	handler := s.handler
	s.mu.Unlock()
	if handler != nil {
		handler(w, r)
		return
	}
	_ = count
	w.WriteHeader(http.StatusNotFound)
}

func (s *githubStub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func (s *githubStub) last() *http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) == 0 {
		return nil
	}
	return s.requests[len(s.requests)-1]
}

// newStubDeployInfo 构造一个只连假 GitHub 的 deployInfo（不读 git / 环境变量）。
func newStubDeployInfo(t *testing.T, stub *githubStub, clock func() time.Time) *deployInfo {
	t.Helper()
	server := httptest.NewServer(stub)
	t.Cleanup(server.Close)
	return &deployInfo{
		baseURL:    server.URL,
		httpClient: server.Client(),
		now:        clock,
		git:        func(_ ...string) string { return "" },
		env:        func(string) string { return "" },
		repoRoot:   "",
	}
}

// setLocal 直接注入本地构建信息（跳过 git 调用）。
func setLocal(d *deployInfo, commit string) {
	short := commit
	if len(short) > 7 {
		short = short[:7]
	}
	d.localCache = map[string]any{
		"repo":         "zhu748/lajdnsma",
		"branch":       "main",
		"commit":       commit,
		"commit_short": short,
		"commit_time":  "",
		"source":       "build",
	}
}

// headResponse 生成 /commits/{branch} 的响应体。
func headResponse(sha string) string {
	return `{"sha":"` + sha + `","commit":{"message":"fix: 面板修复\n\n第二行","committer":{"date":"2026-01-02T03:04:05Z"}}}`
}

func TestCheckUpstreamIdentical(t *testing.T) {
	stub := &githubStub{}
	stub.handler = func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/zhu748/lajdnsma/commits/main") {
			_, _ = w.Write([]byte(headResponse("aaa1111bbb")))
			return
		}
		t.Errorf("未预期的请求 %s", r.URL.Path)
	}
	clock := func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	d := newStubDeployInfo(t, stub, clock)
	setLocal(d, "aaa1111bbb")

	payload := d.checkUpstream(context.Background(), false)
	if payload["status"] != "identical" {
		t.Fatalf("status = %v", payload["status"])
	}
	if payload["up_to_date"] != true {
		t.Fatalf("up_to_date = %v", payload["up_to_date"])
	}
	if payload["commit"] != "aaa1111bbb" || payload["commit_short"] != "aaa1111" {
		t.Fatalf("commit = %v / %v", payload["commit"], payload["commit_short"])
	}
	if payload["commit_time"] != "2026-01-02T03:04:05Z" {
		t.Fatalf("commit_time = %v", payload["commit_time"])
	}
	if payload["message"] != "fix: 面板修复" {
		t.Fatalf("message = %v", payload["message"])
	}
	if stub.count() != 1 {
		t.Fatalf("requests = %d, want 1", stub.count())
	}
}

func TestCheckUpstreamBehind(t *testing.T) {
	stub := &githubStub{}
	stub.handler = func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/repos/zhu748/lajdnsma/commits/main"):
			_, _ = w.Write([]byte(headResponse("ccc3333ddd")))
		case strings.Contains(r.URL.Path, "/compare/"):
			if !strings.HasSuffix(r.URL.Path, "/compare/bbb2222eee...main") {
				t.Errorf("compare 路径 = %s", r.URL.Path)
			}
			_, _ = w.Write([]byte(`{"status":"behind","ahead_by":0,"behind_by":3}`))
		default:
			t.Errorf("未预期的请求 %s", r.URL.Path)
		}
	}
	d := newStubDeployInfo(t, stub, time.Now)
	setLocal(d, "bbb2222eee")

	payload := d.checkUpstream(context.Background(), false)
	if payload["status"] != "behind" {
		t.Fatalf("status = %v", payload["status"])
	}
	if payload["up_to_date"] != false {
		t.Fatalf("up_to_date = %v", payload["up_to_date"])
	}
	if payload["behind_by"] != 3 {
		t.Fatalf("behind_by = %v", payload["behind_by"])
	}
	if payload["error"] != "" {
		t.Fatalf("error = %v", payload["error"])
	}
}

func TestCheckUpstreamErrors(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		wantSubstr string
	}{
		{name: "404 仓库不存在", status: http.StatusNotFound, wantSubstr: "上游仓库或分支不存在（HTTP 404），请确认 DEPLOY_REPO / DEPLOY_BRANCH"},
		{name: "403 限流", status: http.StatusForbidden, wantSubstr: "匿名调用被限流"},
		{name: "401 token 失效", status: http.StatusUnauthorized, wantSubstr: "GitHub Token 无效或已过期（HTTP 401）"},
		{name: "500 其他", status: http.StatusInternalServerError, wantSubstr: "GitHub API 返回 HTTP 500"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stub := &githubStub{}
			stub.handler = func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
			}
			d := newStubDeployInfo(t, stub, time.Now)
			setLocal(d, "aaa1111bbb")

			payload := d.checkUpstream(context.Background(), false)
			errText, _ := payload["error"].(string)
			if !strings.Contains(errText, tc.wantSubstr) {
				t.Fatalf("error = %q, want substring %q", errText, tc.wantSubstr)
			}
			if payload["status"] != "unknown" {
				t.Fatalf("status = %v, want unknown", payload["status"])
			}
			if payload["up_to_date"] != nil {
				t.Fatalf("up_to_date = %v, want nil", payload["up_to_date"])
			}
		})
	}
}

func TestCheckUpstreamLocalUnknown(t *testing.T) {
	stub := &githubStub{}
	stub.handler = func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(headResponse("ccc3333ddd")))
	}
	d := newStubDeployInfo(t, stub, time.Now)
	setLocal(d, "")

	payload := d.checkUpstream(context.Background(), false)
	if payload["error"] != "本地提交未知（镜像未注入 DEPLOY_COMMIT），仅能显示上游最新提交" {
		t.Fatalf("error = %v", payload["error"])
	}
	if payload["commit_short"] != "ccc3333" {
		t.Fatalf("commit_short = %v", payload["commit_short"])
	}
}

func TestCheckUpstreamCacheTTL(t *testing.T) {
	stub := &githubStub{}
	stub.handler = func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(headResponse("aaa1111bbb")))
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := func() time.Time { return now }
	d := newStubDeployInfo(t, stub, clock)
	setLocal(d, "aaa1111bbb")

	// 首次：1 次请求。
	d.checkUpstream(context.Background(), false)
	if stub.count() != 1 {
		t.Fatalf("首次请求数 = %d, want 1", stub.count())
	}

	// 5 秒后 force：仍在 10 秒最小间隔内，命中缓存。
	now = now.Add(5 * time.Second)
	d.checkUpstream(context.Background(), true)
	if stub.count() != 1 {
		t.Fatalf("最小间隔内 force 请求数 = %d, want 1", stub.count())
	}

	// 11 秒后 force：超过最小间隔，重新请求（缓存刷新到 t0+11s）。
	now = now.Add(6 * time.Second)
	d.checkUpstream(context.Background(), true)
	if stub.count() != 2 {
		t.Fatalf("force 后请求数 = %d, want 2", stub.count())
	}

	// 再过 30 秒的普通调用：仍在 60 秒 TTL 内，命中缓存。
	now = now.Add(30 * time.Second)
	d.checkUpstream(context.Background(), false)
	if stub.count() != 2 {
		t.Fatalf("TTL 内请求数 = %d, want 2", stub.count())
	}

	// 超过 60 秒 TTL：普通调用也会重新请求。
	now = now.Add(31 * time.Second)
	d.checkUpstream(context.Background(), false)
	if stub.count() != 3 {
		t.Fatalf("TTL 过期后请求数 = %d, want 3", stub.count())
	}
}

func TestGithubTokenPrecedence(t *testing.T) {
	testSettings(t, func(s *config.Settings) {
		s.GithubToken = ""
		s.EnableStorage = false
		s.StorageDir = ""
	})
	stub := &githubStub{}
	stub.handler = func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(headResponse("aaa1111bbb")))
	}
	d := newStubDeployInfo(t, stub, time.Now)
	setLocal(d, "aaa1111bbb")

	// 运行时 token 优先于文件，且以 Bearer 头发送。
	d.saveGithubToken("runtime_token_value_1234567890")
	if source := d.githubTokenSource(); source != "runtime" {
		t.Fatalf("source = %q, want runtime", source)
	}
	d.checkUpstream(context.Background(), false)
	if got := stub.last().Header.Get("Authorization"); got != "Bearer runtime_token_value_1234567890" {
		t.Fatalf("Authorization = %q", got)
	}

	// 环境变量优先于运行时 token。
	env := map[string]string{"GITHUB_TOKEN": "env_token_value_1234567890"}
	d.env = func(key string) string { return env[key] }
	if source := d.githubTokenSource(); source != "env" {
		t.Fatalf("source = %q, want env", source)
	}
	if got := d.githubToken(); got != "env_token_value_1234567890" {
		t.Fatalf("token = %q", got)
	}

	// settings.GITHUB_TOKEN 优先于 GITHUB_TOKEN 环境变量。
	testSettings(t, func(s *config.Settings) { s.GithubToken = "settings_token_value_123456" })
	if got := d.githubToken(); got != "settings_token_value_123456" {
		t.Fatalf("token = %q", got)
	}

	// GITHUB_READ_TOKEN 兜底。
	testSettings(t, func(s *config.Settings) { s.GithubToken = "" })
	env = map[string]string{"GITHUB_READ_TOKEN": "read_token_value_1234567890"}
	if got := d.githubToken(); got != "read_token_value_1234567890" {
		t.Fatalf("token = %q", got)
	}
}

func TestSaveGithubTokenToFile(t *testing.T) {
	dir := t.TempDir()
	testSettings(t, func(s *config.Settings) {
		s.EnableStorage = true
		s.StorageDir = dir
		s.GithubToken = ""
	})
	d := &deployInfo{env: func(string) string { return "" }, now: time.Now}

	source := d.saveGithubToken("file_token_value_1234567890")
	if source != "file" {
		t.Fatalf("source = %q, want file", source)
	}
	raw, err := os.ReadFile(filepath.Join(dir, tokenFileName))
	if err != nil {
		t.Fatalf("读取 token 文件: %v", err)
	}
	if string(raw) != "file_token_value_1234567890\n" {
		t.Fatalf("文件内容 = %q", string(raw))
	}
	info, err := os.Stat(filepath.Join(dir, tokenFileName))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("权限 = %v, want 0600", info.Mode().Perm())
	}
	if d.runtimeToken != "" {
		t.Fatalf("落盘后 runtimeToken 应清空，实际 %q", d.runtimeToken)
	}
}

func TestMaskToken(t *testing.T) {
	d := &deployInfo{}
	tests := []struct {
		token string
		want  string
	}{
		{token: "", want: ""},
		{token: "short", want: "*****"},
		{token: "123456789012", want: "************"},
		{token: "ghp_abcdefghijklmnop", want: "ghp_…mnop"},
	}
	for _, tc := range tests {
		if got := d.maskToken(tc.token); got != tc.want {
			t.Fatalf("maskToken(%q) = %q, want %q", tc.token, got, tc.want)
		}
	}
}

func TestDeployPayloadShape(t *testing.T) {
	stub := &githubStub{}
	stub.handler = func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(headResponse("aaa1111bbb")))
	}
	d := newStubDeployInfo(t, stub, time.Now)
	setLocal(d, "aaa1111bbb")

	payload := d.deployPayload(context.Background(), false)
	for _, key := range []string{"repo", "branch", "commit", "commit_short", "commit_time", "source",
		"github_token_set", "github_token_hint", "github_token_source", "upstream"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("缺少字段 %q", key)
		}
	}
	upstream, ok := payload["upstream"].(map[string]any)
	if !ok {
		t.Fatalf("upstream 类型 = %T", payload["upstream"])
	}
	if upstream["status"] != "identical" {
		t.Fatalf("upstream.status = %v", upstream["status"])
	}
}

func TestLocalBuildInfoFromEnv(t *testing.T) {
	env := map[string]string{"DEPLOY_BRANCH": "dev", "DEPLOY_COMMIT": "deadbeefcafe", "DEPLOY_REPO": "me/fork"}
	d := &deployInfo{
		env: func(key string) string { return env[key] },
		git: func(_ ...string) string { return "" },
		now: time.Now,
	}
	info := d.localBuildInfo()
	if info["branch"] != "dev" || info["commit"] != "deadbeefcafe" || info["repo"] != "me/fork" {
		t.Fatalf("info = %v", info)
	}
	if info["source"] != "build" {
		t.Fatalf("source = %v, want build", info["source"])
	}
	if info["commit_short"] != "deadbee" {
		t.Fatalf("commit_short = %v", info["commit_short"])
	}
}

func TestLocalBuildInfoDefaults(t *testing.T) {
	d := &deployInfo{
		env: func(string) string { return "" },
		git: func(_ ...string) string { return "" },
		now: time.Now,
	}
	info := d.localBuildInfo()
	if info["branch"] != defaultBranch || info["repo"] != defaultRepo || info["source"] != "default" {
		t.Fatalf("info = %v", info)
	}
}

func TestSlugFromRemote(t *testing.T) {
	tests := []struct{ url, want string }{
		{"https://github.com/zhu748/lajdnsma.git", "zhu748/lajdnsma"},
		{"git@github.com:zhu748/lajdnsma.git", "zhu748/lajdnsma"},
		{"https://github.com/zhu748/lajdnsma", "zhu748/lajdnsma"},
		{"https://gitlab.com/zhu748/lajdnsma.git", ""},
	}
	for _, tc := range tests {
		if got := slugFromRemote(tc.url); got != tc.want {
			t.Fatalf("slugFromRemote(%q) = %q, want %q", tc.url, got, tc.want)
		}
	}
}
