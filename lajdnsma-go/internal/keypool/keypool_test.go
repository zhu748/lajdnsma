package keypool

import (
	"testing"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/stats"
)

func testSettings() *config.Settings {
	s := config.Load()
	s.KeyRotationStrategy = "fill"
	s.APIKeyDailyLimit = 100
	s.MaxRetryNum = 15
	s.PvpMode = false
	s.PvpKey = ""
	config.Set(s)
	return s
}

func TestParseAPIKeys(t *testing.T) {
	raw := "AIzaSyAAAABBBBCCCCDDDDEEEEFFFFGGGGHHHHI, \"AQ.abcdefghijklmnopqrstuvwxyz0123\"; short\n" +
		"AIzaSyZZZZYYYYXXXXWWWWVVVVUUUUTTTTSSSS"
	got := ParseAPIKeys(raw)
	want := []string{"AIzaSyAAAABBBBCCCCDDDDEEEEFFFFGGGGHHHHI", "AQ.abcdefghijklmnopqrstuvwxyz0123", "AIzaSyZZZZYYYYXXXXWWWWVVVVUUUUTTTTSSSS"}
	if len(got) != len(want) {
		t.Fatalf("got %d keys %v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("key[%d]=%q want %q", i, got[i], want[i])
		}
	}
	if ParseAPIKeys("   ") != nil {
		t.Errorf("blank input should yield nil")
	}
	got = ParseAPIKeys(`{"key": "AIzaSyAAAABBBBCCCCDDDDEEEEFFFFGGGGHHHHI"}`)
	if len(got) != 1 || got[0] != "AIzaSyAAAABBBBCCCCDDDDEEEEFFFFGGGGHHHHI" {
		t.Errorf("json fallback failed: %v", got)
	}
}

func TestCooldownRules(t *testing.T) {
	testSettings()
	p := New()
	now := time.Unix(1_000_000, 0)
	p.SetClock(func() time.Time { return now })
	key := "AIzaSyAAAABBBBCCCCDDDDEEEEFFFFGGGGHHHHI"
	if cd := p.MarkFailure(key, 429, nil, ""); cd != 60 {
		t.Errorf("429 cooldown = %v, want 60", cd)
	}
	if !p.IsCooledDown(key) {
		t.Errorf("key should be cooled down")
	}
	if r := p.PeekCooldownRemaining(key); r <= 0 || r > 60 {
		t.Errorf("remaining = %v", r)
	}
	now = now.Add(61 * time.Second)
	if p.IsCooledDown(key) {
		t.Errorf("cooldown should have expired")
	}
	if cd := p.MarkFailure(key, 500, nil, ""); cd != 5 {
		t.Errorf("500 cooldown = %v, want 5", cd)
	}
	p.ClearCooldown(key)
	if cd := p.MarkFailure(key, 0, nil, ""); cd != 30 {
		t.Errorf("0 cooldown = %v, want 30", cd)
	}
	p.ClearCooldown(key)
	if cd := p.MarkFailure(key, 404, nil, ""); cd != 0 {
		t.Errorf("404 cooldown = %v, want 0", cd)
	}
	f := 12.5
	if cd := p.MarkFailure(key, 429, &f, ""); cd != 12.5 {
		t.Errorf("explicit cooldown = %v, want 12.5", cd)
	}
	p.ClearAllCooldowns()
	p.MarkFailure(key, 401, nil, "bad key")
	if !p.IsBlocked(key) || !p.IsCooledDown(key) {
		t.Errorf("401 should block key")
	}
	if b, ok := p.GetBlock(key); !ok || b.Status != 401 || b.Reason != "bad key" {
		t.Errorf("block = %+v", b)
	}
	if config.Get().DisabledAPIKeys == "" {
		t.Errorf("blocks should be persisted into DISABLED_API_KEYS")
	}
	if n := p.ClearAllCooldowns(); n != 1 {
		t.Errorf("ClearAllCooldowns = %d, want 1", n)
	}
	if p.IsBlocked(key) {
		t.Errorf("block should be cleared")
	}
}

func TestFillIsStickyAndPollingRotates(t *testing.T) {
	s := testSettings()
	s.GeminiAPIKeys = "AIzaSyAAAABBBBCCCCDDDDEEEEFFFFGGGGHHHHI,AIzaSyZZZZYYYYXXXXWWWWVVVVUUUUTTTTSSSS"
	config.Set(s)
	p := New()
	p.SetStats(stats.NewManager())
	if p.Len() != 2 {
		t.Fatalf("len = %d", p.Len())
	}
	a, ok := p.GetAvailableKey()
	if !ok {
		t.Fatal("no key")
	}
	for i := 0; i < 5; i++ {
		b, _ := p.GetAvailableKey()
		if b != a {
			t.Fatalf("fill mode not sticky: %q vs %q", b, a)
		}
	}
	p.MarkFailure(a, 429, nil, "")
	b, _ := p.GetAvailableKey()
	if b == a {
		t.Fatalf("cooldown should move to next key")
	}
	p.ClearCooldown(a)
	s.KeyRotationStrategy = "polling"
	config.Set(s)
	seen := map[string]bool{}
	for i := 0; i < 4; i++ {
		k, _ := p.GetAvailableKey()
		seen[k] = true
	}
	if len(seen) != 2 {
		t.Errorf("polling should rotate over both keys, got %d", len(seen))
	}
}

func TestSelectValidKeysSkipsCooledAndPrefers(t *testing.T) {
	s := testSettings()
	s.GeminiAPIKeys = "AIzaSyAAAABBBBCCCCDDDDEEEEFFFFGGGGHHHHI,AIzaSyZZZZYYYYXXXXWWWWVVVVUUUUTTTTSSSS,AIzaSyQQQQRRRRSSSSTTTTUUUUVVVVWWWWXXXX"
	config.Set(s)
	p := New()
	m := stats.NewManager()
	p.SetStats(m)
	keys := p.Keys()
	p.MarkFailure(keys[0], 429, nil, "")
	// Fill 模式（默认）：每批除亲和重试外只补 1 个密钥（对齐 Python
	// get_available_key 的粘性栈顶语义，api_key_selection.py:244-246）。
	got := p.SelectValidKeys(t.Context(), 2, "stream", "gemini-2.5-flash", nil)
	if len(got) != 1 {
		t.Fatalf("fill mode should select exactly one fresh key, got %d", len(got))
	}
	if got[0] == keys[0] {
		t.Fatalf("cooled key selected")
	}
	// Polling 模式：一批可选多个不同密钥。
	s.KeyRotationStrategy = "polling"
	config.Set(s)
	got = p.SelectValidKeys(t.Context(), 2, "stream", "gemini-2.5-flash", nil)
	if len(got) != 2 || got[0] == got[1] {
		t.Fatalf("polling expected two distinct keys, got %d", len(got))
	}
	for _, k := range got {
		if k == keys[0] {
			t.Errorf("cooled key selected")
		}
	}
	got = p.SelectValidKeys(t.Context(), 2, "stream", "m", []string{keys[1]})
	if len(got) != 2 || got[0] != keys[1] || got[1] != keys[2] {
		t.Fatal("affinity retry should prioritize the original key and fill remaining slots")
	}
	for i := 0; i < 15; i++ {
		m.RecordOutbound(keys[1], "m")
	}
	got = p.SelectValidKeys(t.Context(), 1, "stream", "m", []string{keys[1]})
	if len(got) == 1 && got[0] == keys[1] {
		t.Errorf("key over rpm threshold should be skipped")
	}
}

func TestPVP(t *testing.T) {
	s := testSettings()
	s.GeminiAPIKeys = "AIzaSyAAAABBBBCCCCDDDDEEEEFFFFGGGGHHHHI,AIzaSyZZZZYYYYXXXXWWWWVVVVUUUUTTTTSSSS"
	config.Set(s)
	p := New()
	ResetPVPState()
	s.PvpMode = true
	s.PvpKey = "AIzaSyAAAABBBBCCCCDDDDEEEEFFFFGGGGHHHHI"
	config.Set(s)
	if SanitizePVPSelector(s.PvpKey) != "GHHHHI" {
		t.Errorf("selector sanitize failed: %q", SanitizePVPSelector(s.PvpKey))
	}
	k, ok := p.ResolvePVPKey(false)
	if !ok || k != s.PvpKey {
		t.Fatalf("resolve exact failed: %q %v", k, ok)
	}
	if got, ok := p.GetAvailableKey(); !ok || got != s.PvpKey {
		t.Fatal("PVP should select the pinned key")
	}
	p.RecordBlock(k, 403, "permission denied")
	if _, ok := p.GetAvailableKey(); ok {
		t.Fatal("PVP selected a permanently blocked key")
	}
	s.PvpKey = "#1"
	config.Set(s)
	if k, _ := p.ResolvePVPKey(false); k != "AIzaSyZZZZYYYYXXXXWWWWVVVVUUUUTTTTSSSS" {
		t.Errorf("index selector failed: %q", k)
	}
	s.PvpKey = "nomatch-fragment"
	config.Set(s)
	if _, ok := p.ResolvePVPKey(false); ok {
		t.Errorf("unmatched selector should fail")
	}
}

func TestPVPResolvesHexIDWithOnlyDigits(t *testing.T) {
	testSettings()
	const key = "test-pvp-key-160"
	config.Update(func(s *config.Settings) { s.PvpKey = "key#053224" })
	pool := New()
	pool.SetKeys([]string{key})
	if got, ok := pool.ResolvePVPKey(true); got != key || !ok {
		t.Fatalf("仅含数字的十六进制选择器未匹配，ok = %t", ok)
	}
}
