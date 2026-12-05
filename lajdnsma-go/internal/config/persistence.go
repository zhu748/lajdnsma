package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// 对应 app/config/persistence.py：仅白名单设置写入 STORAGE_DIR/settings.json。

var saveMu sync.Mutex

// pyFloat 按 Python json.dump 的形态输出浮点数（1.0 而不是 1），
// 这样同一份配置在两种实现下写出的 settings.json 逐字节一致。
type pyFloat float64

func (f pyFloat) MarshalJSON() ([]byte, error) {
	v := float64(f)
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return []byte("null"), nil
	}
	s := strconv.FormatFloat(v, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return []byte(s), nil
}

func SettingsPath(s *Settings) string {
	return filepath.Join(s.StorageDir, "settings.json")
}

// Save 把可持久化设置写入 settings.json（仅在 ENABLE_STORAGE 时）。
func Save() error {
	saveMu.Lock()
	defer saveMu.Unlock()
	return saveSettings(Get())
}

// UpdateAndSave writes the new snapshot before publishing it to live readers.
// The update callback only changes the provided settings.
func UpdateAndSave(fn func(*Settings)) error {
	updateMu.Lock()
	defer updateMu.Unlock()
	saveMu.Lock()
	defer saveMu.Unlock()

	s := Get().Clone()
	fn(s)
	if err := saveSettings(s); err != nil {
		return err
	}
	current.Store(s)
	return nil
}

func saveSettings(s *Settings) error {
	if !s.EnableStorage {
		return nil
	}
	if err := os.MkdirAll(s.StorageDir, 0o755); err != nil {
		return fmt.Errorf("创建存储目录失败: %w", err)
	}
	data := make(map[string]any)
	for _, name := range Persistable() {
		sp := SpecByName[name]
		v := sp.Get(s)
		if sp.Kind == KindDict && sp.Field == "Search" {
			v = map[string]any{"search_mode": s.Search.SearchMode, "search_prompt": s.Search.SearchPrompt}
		}
		if v == nil {
			continue
		}
		if fv, ok := v.(float64); ok {
			v = pyFloat(fv)
		}
		data[name] = v
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "    ")
	if err := enc.Encode(data); err != nil {
		return fmt.Errorf("序列化设置失败: %w", err)
	}
	// Python 的 json.dump 不追加行尾换行；去掉 Encoder 自动加的 "\n"。
	payload := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	path := SettingsPath(s)
	f, err := os.CreateTemp(s.StorageDir, "settings-*.tmp")
	if err != nil {
		return fmt.Errorf("写入设置文件失败: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(payload); err != nil {
		f.Close()
		return fmt.Errorf("写入设置文件失败: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("写入设置文件失败: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("写入设置文件失败: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("替换设置文件失败: %w", err)
	}
	return nil
}

// LoadPersisted 读取 settings.json 并覆盖允许持久化的项；返回被忽略的项名。
func LoadPersisted(s *Settings) (ignored []string, err error) {
	if !s.EnableStorage {
		return nil, nil
	}
	raw, err := os.ReadFile(SettingsPath(s))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var parsed map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil || parsed == nil || dec.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("持久化设置文件格式无效，已跳过加载")
	}
	names := make([]string, 0, len(parsed))
	for name := range parsed {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		sp, known := SpecByName[name]
		if !known || !sp.Persist {
			continue
		}
		v, ok := sp.ValidateLoaded(parsed[name])
		if !ok {
			ignored = append(ignored, name)
			continue
		}
		if sp.Kind == KindDict && sp.Field == "Search" {
			m := v.(map[string]any)
			cfg := s.Search
			if b, ok := m["search_mode"].(bool); ok {
				cfg.SearchMode = b
			}
			if str, ok := m["search_prompt"].(string); ok {
				cfg.SearchPrompt = str
			}
			s.Search = cfg
			continue
		}
		sp.Set(s, v)
	}
	return ignored, nil
}

// LoadAll 对应 main.py 的 load_settings：环境变量 + 持久化文件，并设为当前快照。
func LoadAll() (*Settings, []string, error) {
	s := Load()
	ignored, err := LoadPersisted(s)
	if err != nil {
		return s, ignored, err
	}
	Set(s)
	return s, ignored, nil
}
