// 面板凭证更新所需的导出钩子（对应 app/api/dashboard/config_updates.py 里
// 调用 prepare_json_credentials / replace_json_string_credentials 的两处）。
package vertex

import "errors"

// PrepareCredentials 校验并规范化 Google 服务账号凭证 JSON。
// 返回的是可直接回传的规范化对象列表（已按身份去重）。
func (m *Manager) PrepareCredentials(raw string) ([]map[string]any, error) {
	entries, err := prepareJSONCredentials(raw)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.toInfo())
	}
	return out, nil
}

// ReplaceCredentials 用准备好的凭证整体替换 json_string 来源的凭证（保留其他来源）。
func (m *Manager) ReplaceCredentials(prepared []map[string]any) error {
	entries := make([]*credentialEntry, 0, len(prepared))
	for _, info := range prepared {
		entry, err := credentialEntryFromInfo(info)
		if err != nil {
			return err
		}
		entries = append(entries, entry)
	}
	manager := m.CredentialManager()
	if manager == nil {
		return errors.New("凭证管理器尚未初始化")
	}
	manager.replaceJSONStringCredentials(entries)
	return nil
}

// CredentialCount 返回当前凭证数量。
func (m *Manager) CredentialCount() int {
	manager := m.CredentialManager()
	if manager == nil {
		return 0
	}
	return manager.GetTotalCredentials()
}

// toInfo 把凭证对象还原成服务账号 JSON 形态（供面板回显）。
func (e *credentialEntry) toInfo() map[string]any {
	if e == nil || e.Credential == nil {
		return map[string]any{}
	}
	info := map[string]any{
		"type":           "service_account",
		"project_id":     e.Credential.ProjectID,
		"private_key_id": e.Credential.PrivateKeyID,
		"private_key":    e.Credential.PrivateKeyPEM,
		"client_email":   e.Credential.ClientEmail,
		"token_uri":      e.Credential.TokenURI,
	}
	if e.Credential.QuotaProjectID != "" {
		info["quota_project_id"] = e.Credential.QuotaProjectID
	}
	return info
}
