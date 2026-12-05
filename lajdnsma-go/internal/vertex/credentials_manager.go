// 对应 app/vertex/credentials_manager.py：多凭证管理（文件凭证 + JSON 字符串凭证 +
// 令牌缓存 50 分钟 TTL）。

package vertex

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// credentialEntry 对应内存凭证字典 {"credentials", "project_id", "source"}。
type credentialEntry struct {
	Credential *Credential
	ProjectID  string
	Source     string
}

// fileCredentialCache 对应 _file_cred_cache 的 value：(mtime_ns, size, credentials, project_id)。
type fileCredentialCache struct {
	mtimeNS   int64
	size      int64
	cred      *Credential
	projectID string
}

// CredentialManager 对应 credentials_manager.CredentialManager。
type CredentialManager struct {
	mu               sync.Mutex
	credentialsDir   string
	credentialsPath  string
	credentialsFiles []string
	inMemory         []*credentialEntry
	fileCredCache    map[string]*fileCredentialCache
}

// newCredentialManager 对应 CredentialManager()（构造即加载文件凭证列表）。
func newCredentialManager(ctx context.Context, dir, explicitPath string) *CredentialManager {
	manager := &CredentialManager{
		credentialsDir:  dir,
		credentialsPath: explicitPath,
		fileCredCache:   map[string]*fileCredentialCache{},
	}
	manager.loadCredentialsList(ctx)
	return manager
}

// isJSONSpace 对应 Python str.isspace() 覆盖的空白字符。
func isJSONSpace(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return true
	}
	return false
}

// containsNonFiniteConstant 对应 json.JSONDecoder(parse_constant=...) 的行为：
// 字符串字面量之外的 NaN / Infinity / -Infinity 一律视为非法。
func containsNonFiniteConstant(text string) bool {
	inString := false
	escaped := false
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case ch == '\\':
				escaped = true
			case ch == '"':
				inString = false
			}
			continue
		}
		if ch == '"' {
			inString = true
			continue
		}
		if strings.HasPrefix(text[i:], "NaN") || strings.HasPrefix(text[i:], "Infinity") {
			return true
		}
	}
	return false
}

// parseCredentialsJSON 对应 parse_credentials_json：解析完整对象、数组，
// 或逗号/空白分隔的多个对象。
func parseCredentialsJSON(text string) ([]map[string]any, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("凭证 JSON 不能为空")
	}
	trimmed := strings.TrimSpace(text)
	if containsNonFiniteConstant(trimmed) {
		return nil, fmt.Errorf("凭证 JSON 不允许非有限数字")
	}
	items := make([]any, 0, 4)
	position := 0
	for position < len(trimmed) {
		decoder := json.NewDecoder(strings.NewReader(trimmed[position:]))
		decoder.UseNumber()
		var item any
		if err := decoder.Decode(&item); err != nil {
			return nil, fmt.Errorf("凭证 JSON 格式无效（位置 %d）", position+int(decoder.InputOffset()))
		}
		end := position + int(decoder.InputOffset())
		if list, ok := item.([]any); ok {
			if position != 0 || strings.TrimSpace(trimmed[end:]) != "" {
				return nil, fmt.Errorf("凭证数组必须是完整 JSON")
			}
			items = append(items, list...)
		} else {
			items = append(items, item)
		}
		position = end
		for position < len(trimmed) && isJSONSpace(trimmed[position]) {
			position++
		}
		if position < len(trimmed) && trimmed[position] == ',' {
			position++
			for position < len(trimmed) && isJSONSpace(trimmed[position]) {
				position++
			}
			if position == len(trimmed) {
				return nil, fmt.Errorf("凭证 JSON 末尾不能有逗号")
			}
		}
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("凭证必须是非空 JSON 对象或对象数组")
	}
	objects := make([]map[string]any, 0, len(items))
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("凭证必须是非空 JSON 对象或对象数组")
		}
		objects = append(objects, object)
	}
	return objects, nil
}

// parseMultipleJSONCredentials 对应 parse_multiple_json_credentials：
// 启动期兼容包装，非法配置只记录警告并返回空列表。
func parseMultipleJSONCredentials(ctx context.Context, text string) []map[string]any {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	objects, err := parseCredentialsJSON(text)
	if err != nil {
		warnLog(ctx, err.Error())
		return nil
	}
	return objects
}

// credentialEntryFromInfo 对应 _credential_entry：校验必填字段并构造凭证对象。
func credentialEntryFromInfo(info map[string]any) (*credentialEntry, error) {
	required := []string{"project_id", "private_key_id", "private_key", "client_email", "token_uri"}
	if kind, _ := info["type"].(string); kind != "service_account" {
		return nil, fmt.Errorf("凭证类型必须为 service_account")
	}
	for _, field := range required {
		value, ok := info[field].(string)
		if !ok || strings.TrimSpace(value) == "" {
			return nil, fmt.Errorf("凭证缺少有效的服务账号必填字段")
		}
	}
	credential := &Credential{
		ProjectID:      info["project_id"].(string),
		ClientEmail:    info["client_email"].(string),
		PrivateKeyID:   info["private_key_id"].(string),
		PrivateKeyPEM:  info["private_key"].(string),
		TokenURI:       info["token_uri"].(string),
		QuotaProjectID: stringField(info, "quota_project_id"),
		Scopes:         []string{cloudPlatformScope},
		Source:         "json_string",
	}
	if _, err := credential.privateKey(); err != nil {
		// SDK 异常可能包含私钥材料，绝不回显原始错误。
		return nil, fmt.Errorf("服务账号凭证或私钥无效")
	}
	return &credentialEntry{Credential: credential, ProjectID: credential.ProjectID, Source: "json_string"}, nil
}

// stringField 读取可选字符串字段（缺失或类型不符时返回空串）。
func stringField(info map[string]any, key string) string {
	value, _ := info[key].(string)
	return value
}

// prepareJSONCredentials 对应 prepare_json_credentials：先整体校验，再按身份去重。
func prepareJSONCredentials(text string) ([]*credentialEntry, error) {
	objects, err := parseCredentialsJSON(text)
	if err != nil {
		return nil, err
	}
	prepared := make([]*credentialEntry, 0, len(objects))
	identities := map[credentialIdentity]struct{}{}
	for _, info := range objects {
		entry, err := credentialEntryFromInfo(info)
		if err != nil {
			return nil, err
		}
		identity := entry.Credential.identity()
		if _, seen := identities[identity]; seen {
			continue
		}
		prepared = append(prepared, entry)
		identities[identity] = struct{}{}
	}
	return prepared, nil
}

// replaceJSONStringCredentials 对应 replace_json_string_credentials：
// 一次性替换 json_string 来源的凭证，保留其他来源。
func (m *CredentialManager) replaceJSONStringCredentials(prepared []*credentialEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	retained := make([]*credentialEntry, 0, len(m.inMemory))
	for _, item := range m.inMemory {
		if item.Source != "json_string" {
			retained = append(retained, item)
		}
	}
	m.inMemory = append(retained, prepared...)
}

// addCredentialFromJSON 对应 add_credential_from_json。
func (m *CredentialManager) addCredentialFromJSON(ctx context.Context, info map[string]any) bool {
	entry, err := credentialEntryFromInfo(info)
	if err != nil {
		warnLog(ctx, err.Error())
		return false
	}
	identity := entry.Credential.identity()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, item := range m.inMemory {
		if item.Credential.identity() == identity {
			return false
		}
	}
	m.inMemory = append(m.inMemory, entry)
	return true
}

// loadCredentialsFromJSONList 对应 load_credentials_from_json_list。
func (m *CredentialManager) loadCredentialsFromJSONList(ctx context.Context, jsonList []map[string]any) int {
	count := 0
	for _, info := range jsonList {
		if m.addCredentialFromJSON(ctx, info) {
			count++
		}
	}
	if count > 0 {
		infoLog(ctx, fmt.Sprintf("已从 JSON 列表新增 %d 个内存凭证", count))
	}
	return count
}

// loadCredentialsList 对应 load_credentials_list：重新扫描凭证文件。
func (m *CredentialManager) loadCredentialsList(ctx context.Context) bool {
	var files []string
	if m.credentialsPath != "" {
		files = []string{m.credentialsPath}
	} else {
		matches, err := filepath.Glob(filepath.Join(m.credentialsDir, "*.json"))
		if err != nil {
			matches = nil
		}
		files = matches
	}
	m.mu.Lock()
	m.credentialsFiles = files
	valid := make(map[string]struct{}, len(files))
	for _, path := range files {
		valid[path] = struct{}{}
	}
	for path := range m.fileCredCache {
		if _, ok := valid[path]; !ok {
			delete(m.fileCredCache, path)
		}
	}
	names := make([]string, 0, len(files))
	for _, path := range files {
		names = append(names, filepath.Base(path))
	}
	m.mu.Unlock()

	if len(files) > 0 {
		infoLog(ctx, fmt.Sprintf("发现 %d 个凭证文件：%s", len(files), pyStrList(names)))
	}
	return m.GetTotalCredentials() > 0
}

// refreshCredentialsList 对应 refresh_credentials_list。
func (m *CredentialManager) refreshCredentialsList(ctx context.Context) bool {
	m.mu.Lock()
	oldFileCount := len(m.credentialsFiles)
	m.mu.Unlock()
	m.loadCredentialsList(ctx)
	m.mu.Lock()
	newFileCount := len(m.credentialsFiles)
	m.mu.Unlock()

	if oldFileCount != newFileCount {
		infoLog(ctx, fmt.Sprintf("凭证文件数量已更新：%d → %d", oldFileCount, newFileCount))
	}
	total := m.GetTotalCredentials()
	debugLog(ctx, fmt.Sprintf("凭证刷新检查：当前共 %d 个可用凭证", total))
	return total > 0
}

// GetTotalCredentials 对应 get_total_credentials（文件 + 内存）。
func (m *CredentialManager) GetTotalCredentials() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.credentialsFiles) + len(m.inMemory)
}

// loadFileCredential 对应 _load_file_credential：按 (mtime_ns, size) 缓存解析结果。
func (m *CredentialManager) loadFileCredential(path string) (*Credential, string, error) {
	stat, err := os.Stat(path)
	if err != nil {
		return nil, "", err
	}
	m.mu.Lock()
	cached := m.fileCredCache[path]
	m.mu.Unlock()
	if cached != nil && cached.mtimeNS == stat.ModTime().UnixNano() && cached.size == stat.Size() {
		return cached.cred, cached.projectID, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var info serviceAccountInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, "", err
	}
	credential := &Credential{
		ProjectID:      info.ProjectID,
		ClientEmail:    info.ClientEmail,
		PrivateKeyID:   info.PrivateKeyID,
		PrivateKeyPEM:  info.PrivateKey,
		TokenURI:       info.TokenURI,
		QuotaProjectID: info.QuotaProjectID,
		Scopes:         []string{cloudPlatformScope},
		Source:         "file",
	}
	if _, err := credential.privateKey(); err != nil {
		return nil, "", err
	}
	m.mu.Lock()
	m.fileCredCache[path] = &fileCredentialCache{
		mtimeNS:   stat.ModTime().UnixNano(),
		size:      stat.Size(),
		cred:      credential,
		projectID: credential.ProjectID,
	}
	m.mu.Unlock()
	return credential, credential.ProjectID, nil
}

// credentialSource 对应 get_random_credentials 里的 all_sources 元素。
type credentialSource struct {
	kind          string
	path          string
	memory        *credentialEntry
	originalIndex int
}

// GetRandomCredentials 对应 get_random_credentials：随机顺序尝试每个来源。
func (m *CredentialManager) GetRandomCredentials(ctx context.Context) (*Credential, string) {
	m.mu.Lock()
	sources := make([]credentialSource, 0, len(m.credentialsFiles)+len(m.inMemory))
	for _, path := range m.credentialsFiles {
		sources = append(sources, credentialSource{kind: "file", path: path})
	}
	for index, entry := range m.inMemory {
		sources = append(sources, credentialSource{kind: "memory_object", memory: entry, originalIndex: index})
	}
	m.mu.Unlock()

	if len(sources) == 0 {
		warnLog(ctx, "无可供选择的凭证：文件和内存凭证均为空")
		return nil, ""
	}

	order := make([]int, len(sources))
	for i := range order {
		order[i] = i
	}
	for i := len(order) - 1; i > 0; i-- {
		j := randomInt(0, i)
		order[i], order[j] = order[j], order[i]
	}

	for _, index := range order {
		source := sources[index]
		switch source.kind {
		case "file":
			base := filepath.Base(source.path)
			debugLog(ctx, fmt.Sprintf("正在加载凭证文件：%s", base))
			credential, projectID, err := m.loadFileCredential(source.path)
			if err != nil {
				m.mu.Lock()
				delete(m.fileCredCache, source.path)
				m.mu.Unlock()
				errorLog(ctx, fmt.Sprintf("凭证文件 %s 加载失败：%v；尝试下一个来源", base, err))
				continue
			}
			infoLog(ctx, fmt.Sprintf("凭证文件 %s 加载成功，项目=%s", base, projectID))
			return credential, projectID
		case "memory_object":
			entry := source.memory
			if entry != nil && entry.Credential != nil && entry.ProjectID != "" {
				infoLog(ctx, fmt.Sprintf("使用项目 %s 的内存凭证，来源=%s", entry.ProjectID, entry.Source))
				return entry.Credential, entry.ProjectID
			}
			errorSource := "未知"
			if entry != nil && entry.Source != "" {
				errorSource = entry.Source
			}
			_ = errorSource
			warnLog(ctx, fmt.Sprintf("第 %d 个内存凭证缺少凭证对象或项目编号，已跳过", source.originalIndex))
		}
	}
	warnLog(ctx, "所有凭证来源均加载失败")
	return nil, ""
}

// pyStrList 对应 Python 的 list[str] repr，例如 ['a.json', 'b.json']。
func pyStrList(items []string) string {
	quoted := make([]string, 0, len(items))
	for _, item := range items {
		quoted = append(quoted, "'"+item+"'")
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// credentialManagerCache 供 Manager 在配置变更后重建凭证管理器时复用（保留内存凭证）。
func (m *CredentialManager) snapshotInMemory() []*credentialEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*credentialEntry(nil), m.inMemory...)
}

// nowUnix 便于测试替换（当前仅用于日志时间戳占位）。
func nowUnix() int64 { return time.Now().Unix() }
