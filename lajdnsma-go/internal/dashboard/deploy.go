// deploy.go 对应 app/utils/deploy_info.py + app/api/dashboard/deploy.py：
// GET /deploy-info，返回本机运行的分支/提交以及与 GitHub 上游的领先落后关系。
//
// 分支与提交的取值顺序（与 Python 一致）：
//  1. 构建期注入的环境变量 DEPLOY_BRANCH / DEPLOY_COMMIT（镜像里没有 .git）；
//  2. 源码目录里的 .git；
//  3. 都没有时退回默认分支 zhu748/lajdnsma@main，并把 commit 标成未知。
//
// 上游比对结果缓存 60 秒；面板显式「检查」（?check=true）时绕过缓存，
// 但仍保留 10 秒最小间隔防连点。完整 token 永不回显，只返回 mask 提示。
package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/httpx"
	"lajdnsma-go/internal/logging"
)

const (
	// defaultRepo / defaultBranch 对应 DEFAULT_REPO / DEFAULT_BRANCH。
	defaultRepo   = "zhu748/lajdnsma"
	defaultBranch = "main"
	// defaultGithubAPIBase 对应 _GITHUB_API_BASE 的默认值。
	defaultGithubAPIBase = "https://api.github.com"
	// upstreamCacheTTL / upstreamMinInterval 对应 _CACHE_TTL / _MIN_INTERVAL。
	upstreamCacheTTL    = 60 * time.Second
	upstreamMinInterval = 10 * time.Second
	// tokenFileName 对应 _TOKEN_FILE_NAME。
	tokenFileName = "github_token"
)

// remoteSlugPattern 对应 _slug_from_remote 的正则。
var remoteSlugPattern = regexp.MustCompile(`github\.com[:/]+([^/\s]+)/([^/\s]+?)(?:\.git)?$`)

// deployInfo 持有部署信息缓存与 token 状态（Python 的模块级全局变量）。
type deployInfo struct {
	mu            sync.Mutex
	localCache    map[string]any
	upstreamCache map[string]any
	upstreamAt    time.Time
	runtimeToken  string
	lastError     string

	baseURL    string
	httpClient *http.Client
	now        func() time.Time
	git        func(args ...string) string
	env        func(string) string
	repoRoot   string
}

// newDeployInfo 创建部署信息持有者；baseURL 取自 GITHUB_API_BASE。
func newDeployInfo() *deployInfo {
	base := strings.TrimRight(os.Getenv("GITHUB_API_BASE"), "/")
	if base == "" {
		base = defaultGithubAPIBase
	}
	return &deployInfo{
		baseURL:    base,
		httpClient: httpx.Default,
		now:        time.Now,
		git:        runGit,
		env:        os.Getenv,
		repoRoot:   findRepoRoot(),
	}
}

// defaultDeploy 是面板使用的默认部署信息实例。
var defaultDeploy = newDeployInfo()

// findRepoRoot 对应 _find_repo_root：向上查找 .git 或 go.mod。
func findRepoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		for _, marker := range []string{".git", "go.mod", "pyproject.toml"} {
			if _, statErr := os.Stat(filepath.Join(dir, marker)); statErr == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir || parent == "" {
			return ""
		}
		dir = parent
	}
}

// runGit 对应 _git：任何失败都返回空字符串。
func runGit(args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmdArgs := append([]string{"-C", findRepoRoot()}, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// slugFromRemote 对应 _slug_from_remote。
func slugFromRemote(url string) string {
	if url == "" {
		return ""
	}
	match := remoteSlugPattern.FindStringSubmatch(strings.TrimSpace(url))
	if match == nil {
		return ""
	}
	return match[1] + "/" + match[2]
}

// localBuildInfo 对应 local_build_info：首次调用后缓存。
func (d *deployInfo) localBuildInfo() map[string]any {
	d.mu.Lock()
	if d.localCache != nil {
		cached := d.localCache
		d.mu.Unlock()
		return cached
	}
	gitFn, envFn := d.git, d.env
	d.mu.Unlock()

	envBranch := strings.TrimSpace(envFn("DEPLOY_BRANCH"))
	envCommit := strings.TrimSpace(envFn("DEPLOY_COMMIT"))
	gitBranch := gitFn("rev-parse", "--abbrev-ref", "HEAD")
	gitCommit := gitFn("rev-parse", "HEAD")

	source := "default"
	switch {
	case envBranch != "" || envCommit != "":
		source = "build"
	case gitBranch != "" && gitBranch != "HEAD":
		source = "git"
	}

	branch := envBranch
	if branch == "" {
		if gitBranch != "HEAD" {
			branch = gitBranch
		}
	}
	if branch == "" {
		branch = defaultBranch
	}
	commit := envCommit
	if commit == "" {
		commit = gitCommit
	}
	commitTime := ""
	if commit != "" && envCommit == "" {
		commitTime = gitFn("log", "-1", "--format=%cI")
	}
	repo := strings.TrimSpace(envFn("DEPLOY_REPO"))
	if repo == "" {
		repo = slugFromRemote(gitFn("remote", "get-url", "origin"))
		if repo == "" {
			repo = defaultRepo
		}
	}

	commitShort := ""
	if commit != "" && len(commit) > 7 {
		commitShort = commit[:7]
	} else if commit != "" {
		commitShort = commit
	}

	info := map[string]any{
		"repo":         repo,
		"branch":       branch,
		"commit":       commit,
		"commit_short": commitShort,
		"commit_time":  commitTime,
		"source":       source,
	}
	shortForLog := commitShort
	if shortForLog == "" {
		shortForLog = "未知"
	}
	logging.Infof(context.Background(), fmt.Sprintf("部署信息: 分支 %s, 提交 %s（来源 %s）, 上游仓库 %s",
		branch, shortForLog, source, repo))

	d.mu.Lock()
	d.localCache = info
	d.mu.Unlock()
	return info
}

// tokenFile 对应 _token_file：未开启 ENABLE_STORAGE 时返回空串。
func (d *deployInfo) tokenFile() string {
	settings := config.Get()
	if !settings.EnableStorage {
		return ""
	}
	storageDir := strings.TrimSpace(settings.StorageDir)
	if storageDir == "" {
		return ""
	}
	return filepath.Join(storageDir, tokenFileName)
}

// readTokenFile 对应 _read_token_file。
func (d *deployInfo) readTokenFile() string {
	path := d.tokenFile()
	if path == "" {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// envToken 对应 env_token：settings.GITHUB_TOKEN > GITHUB_TOKEN > GITHUB_READ_TOKEN。
func (d *deployInfo) envToken() string {
	if token := strings.TrimSpace(config.Get().GithubToken); token != "" {
		return token
	}
	if token := strings.TrimSpace(d.env("GITHUB_TOKEN")); token != "" {
		return token
	}
	return strings.TrimSpace(d.env("GITHUB_READ_TOKEN"))
}

// githubToken 对应 github_token：环境变量 > 本次运行 > 文件。
func (d *deployInfo) githubToken() string {
	if token := d.envToken(); token != "" {
		return token
	}
	d.mu.Lock()
	runtimeToken := d.runtimeToken
	d.mu.Unlock()
	if runtimeToken != "" {
		return runtimeToken
	}
	return d.readTokenFile()
}

// githubTokenSource 对应 github_token_source：env / runtime / file / none。
func (d *deployInfo) githubTokenSource() string {
	if d.envToken() != "" {
		return "env"
	}
	d.mu.Lock()
	runtimeToken := d.runtimeToken
	d.mu.Unlock()
	if runtimeToken != "" {
		return "runtime"
	}
	if d.readTokenFile() != "" {
		return "file"
	}
	return "none"
}

// maskToken 对应 mask_token：只暴露首尾各 4 位。
func (d *deployInfo) maskToken(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	runes := []rune(token)
	if len(runes) <= 12 {
		return strings.Repeat("*", len(runes))
	}
	return string(runes[:4]) + "…" + string(runes[len(runes)-4:])
}

// invalidateUpstreamCache 对应 invalidate_upstream_cache。
func (d *deployInfo) invalidateUpstreamCache() {
	d.mu.Lock()
	d.upstreamCache = nil
	d.upstreamAt = time.Time{}
	d.lastError = ""
	d.mu.Unlock()
}

// saveGithubToken 对应 save_github_token：空串表示清除，返回当前生效来源。
func (d *deployInfo) saveGithubToken(token string) string {
	token = strings.TrimSpace(token)
	d.mu.Lock()
	d.runtimeToken = token
	d.mu.Unlock()
	d.invalidateUpstreamCache()

	path := d.tokenFile()
	written := false
	if path != "" {
		if err := writeTokenFile(path, token); err != nil {
			logging.Warnf(context.Background(), fmt.Sprintf("部署信息: GitHub Token 写入文件失败: %s", err.Error()))
		} else {
			written = true
		}
	}
	if written {
		// 已经落盘：来源交给文件判断，面板才能提示「已保存到本机」。
		d.mu.Lock()
		d.runtimeToken = ""
		d.mu.Unlock()
	}
	return d.githubTokenSource()
}

// writeTokenFile 以 0600 原子写入 token 文件（Python 的 tmp + fsync + replace）。
func writeTokenFile(path, token string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	content := ""
	if token != "" {
		content = token + "\n"
	}
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = file.WriteString(content); err != nil {
		file.Close()
		return err
	}
	if err = file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err = os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// githubHeaders 对应 _github_headers。
func (d *deployInfo) githubHeaders() map[string]string {
	headers := map[string]string{
		"Accept":               "application/vnd.github+json",
		"X-GitHub-Api-Version": "2022-11-28",
		"User-Agent":           "hajimi-gateway",
	}
	if token := d.githubToken(); token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	return headers
}

// githubGetWithError 对应 _github_get_with_error：返回 (json, 错误提示)。
func (d *deployInfo) githubGetWithError(ctx context.Context, path string) (map[string]any, string) {
	url := d.baseURL + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		logging.Warnf(ctx, fmt.Sprintf("部署信息: 访问 GitHub API 失败（%s）: %s", path, err.Error()))
		return nil, "无法访问 GitHub（InvalidURL），请检查网络或代理"
	}
	for key, value := range d.githubHeaders() {
		req.Header.Set(key, value)
	}

	client := d.httpClient
	if client == nil {
		client = httpx.Default
	}
	clientCopy := *client
	clientCopy.Timeout = 6 * time.Second
	resp, err := clientCopy.Do(req)
	if err != nil {
		logging.Warnf(ctx, fmt.Sprintf("部署信息: 访问 GitHub API 失败（%s）: %s", path, err.Error()))
		return nil, fmt.Sprintf("无法访问 GitHub（%s），请检查网络或代理", errTypeName(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		raw, readErr := httpx.ReadAll(resp)
		if readErr != nil {
			return nil, "GitHub 返回的内容无法解析"
		}
		var parsed map[string]any
		if decodeErr := json.Unmarshal(raw, &parsed); decodeErr != nil {
			return nil, "GitHub 返回的内容无法解析"
		}
		return parsed, ""
	}
	if resp.StatusCode == http.StatusNotFound {
		logging.Warnf(ctx, fmt.Sprintf("部署信息: GitHub API 404（%s）——分支或仓库不存在", path))
		return nil, "上游仓库或分支不存在（HTTP 404），请确认 DEPLOY_REPO / DEPLOY_BRANCH"
	}
	logging.Warnf(ctx, fmt.Sprintf("部署信息: GitHub API 返回 HTTP %d（%s）", resp.StatusCode, path))
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Sprintf("GitHub API 返回 HTTP %d（匿名调用被限流），在「部署信息」卡片里填入 GitHub Token 即可恢复",
			resp.StatusCode)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, "GitHub Token 无效或已过期（HTTP 401），请在「部署信息」卡片中重新设置"
	}
	return nil, fmt.Sprintf("GitHub API 返回 HTTP %d", resp.StatusCode)
}

// errTypeName 近似 Python 的 type(exc).__name__。
func errTypeName(err error) string {
	text := err.Error()
	switch {
	case strings.Contains(text, "context deadline exceeded"), strings.Contains(text, "Client.Timeout"):
		return "TimeoutError"
	case strings.Contains(text, "connection refused"):
		return "ClientConnectorError"
	case strings.Contains(text, "no such host"):
		return "ClientConnectorDNSError"
	}
	return "ClientError"
}

// nowISO 对应 _now_iso：带时区的秒级 ISO 8601。
func (d *deployInfo) nowISO() string {
	return d.now().Format("2006-01-02T15:04:05-07:00")
}

// checkUpstream 对应 check_upstream：与 GitHub 分支头比对。
func (d *deployInfo) checkUpstream(ctx context.Context, force bool) map[string]any {
	now := d.now()
	d.mu.Lock()
	cached := d.upstreamCache
	at := d.upstreamAt
	d.mu.Unlock()
	if cached != nil {
		ttl := upstreamCacheTTL
		if force {
			ttl = upstreamMinInterval
		}
		if now.Sub(at) < ttl {
			return cached
		}
	}

	local := d.localBuildInfo()
	repo, _ := local["repo"].(string)
	branch, _ := local["branch"].(string)

	payload := map[string]any{
		"status":       "unknown",
		"up_to_date":   nil,
		"commit":       "",
		"commit_short": "",
		"commit_time":  "",
		"message":      "",
		"ahead_by":     0,
		"behind_by":    0,
		"error":        "",
		"checked_at":   d.nowISO(),
	}

	head, errText := d.githubGetWithError(ctx, fmt.Sprintf("/repos/%s/commits/%s", repo, branch))
	if head == nil {
		message := errText
		if message == "" {
			message = "无法读取 GitHub 上游分支，请检查网络或仓库地址"
		}
		payload["error"] = message
		return d.storeUpstream(payload, now)
	}

	commit := pyStrOr(head["sha"], "")
	payload["commit"] = commit
	payload["commit_short"] = truncateBytes(commit, 7)
	commitInfo, _ := head["commit"].(map[string]any)
	payload["commit_time"] = commitDate(commitInfo)
	payload["message"] = truncateBytes(firstLine(pyStrOr(commitInfo["message"], "")), 120)

	localCommit, _ := local["commit"].(string)
	if localCommit == "" {
		payload["error"] = "本地提交未知（镜像未注入 DEPLOY_COMMIT），仅能显示上游最新提交"
		return d.storeUpstream(payload, now)
	}

	if localCommit == commit {
		payload["status"] = "identical"
		payload["up_to_date"] = true
	} else {
		comparison, cmpErr := d.githubGetWithError(ctx,
			fmt.Sprintf("/repos/%s/compare/%s...%s", repo, localCommit, branch))
		if comparison != nil {
			status := pyStrOr(comparison["status"], "unknown")
			if status != "ahead" && status != "behind" && status != "diverged" {
				status = "unknown"
			}
			payload["status"] = status
			payload["ahead_by"] = pyIntOr(comparison["ahead_by"])
			payload["behind_by"] = pyIntOr(comparison["behind_by"])
			payload["up_to_date"] = status == "identical"
		} else {
			payload["status"] = "diverged"
			payload["up_to_date"] = false
			if cmpErr == "" {
				cmpErr = "无法比对提交历史，仅能确认本地与上游提交不同"
			}
			payload["error"] = cmpErr
		}
	}

	if payload["status"] == "identical" {
		payload["up_to_date"] = true
	}
	localShort, _ := local["commit_short"].(string)
	if localShort == "" {
		localShort = "未知"
	}
	logging.Infof(ctx, fmt.Sprintf("部署信息: 分支 %s 本地 %s / 上游 %s → %s",
		branch, localShort, pyStrOr(payload["commit_short"], ""), pyStrOr(payload["status"], "")))
	return d.storeUpstream(payload, now)
}

// storeUpstream 写入比对缓存并返回 payload。
func (d *deployInfo) storeUpstream(payload map[string]any, at time.Time) map[string]any {
	d.mu.Lock()
	d.upstreamCache = payload
	d.upstreamAt = at
	d.mu.Unlock()
	return payload
}

// deployPayload 对应 deploy_payload：本地构建信息 + 上游比对结果。
func (d *deployInfo) deployPayload(ctx context.Context, force bool) map[string]any {
	local := d.localBuildInfo()
	upstream := d.checkUpstream(ctx, force)
	token := d.githubToken()

	payload := make(map[string]any, len(local)+4)
	for key, value := range local {
		payload[key] = value
	}
	payload["github_token_set"] = token != ""
	payload["github_token_hint"] = d.maskToken(token)
	payload["github_token_source"] = d.githubTokenSource()
	payload["upstream"] = upstream
	return payload
}

// commitDate 取 committer.date，缺失时退回 author.date。
func commitDate(commitInfo map[string]any) string {
	if committer, ok := commitInfo["committer"].(map[string]any); ok {
		if date := pyStrOr(committer["date"], ""); date != "" {
			return date
		}
	}
	if author, ok := commitInfo["author"].(map[string]any); ok {
		return pyStrOr(author["date"], "")
	}
	return ""
}

// firstLine 对应 str.splitlines()[0]。
func firstLine(text string) string {
	if text == "" {
		return ""
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.SplitN(text, "\n", 2)[0]
}

// truncateBytes 对应 Python 的 s[:n]（按字节截断）。
func truncateBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

// pyStrOr 返回字符串值，缺失或非字符串时使用默认值。
func pyStrOr(value any, fallback string) string {
	if text, ok := value.(string); ok {
		return text
	}
	if value == nil {
		return fallback
	}
	return fallback
}

// pyIntOr 对应 int(value or 0)。
func pyIntOr(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	case json.Number:
		n, err := strconv.Atoi(typed.String())
		if err != nil {
			return 0
		}
		return n
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(typed))
		if err != nil {
			return 0
		}
		return n
	}
	return 0
}

// handleDeployInfo 对应 GET /deploy-info?check=false。
func (h *Handler) handleDeployInfo(w http.ResponseWriter, r *http.Request) {
	check, ok := queryBool(w, r, "check", false)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, h.deploy.deployPayload(r.Context(), check))
}
