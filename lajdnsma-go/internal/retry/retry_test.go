package retry

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/keypool"
)

// withSettings 在克隆的配置上修改，测试结束后恢复原配置。
func withSettings(t *testing.T, mutate func(*config.Settings)) {
	t.Helper()
	old := config.Get()
	next := old.Clone()
	mutate(next)
	config.Set(next)
	t.Cleanup(func() { config.Set(old) })
}

// testKey 生成形如 Gemini 密钥的字符串（仅用于 keypool 解析/资格判断）。
func testKey(fill string) string {
	return "AIzaSy" + strings.Repeat(fill, 33)
}

func newPool(t *testing.T, keys ...string) *keypool.Pool {
	t.Helper()
	p := keypool.New()
	p.SetKeys(keys)
	if p.Len() != len(keys) {
		t.Fatalf("keypool 长度 = %d，期望 %d", p.Len(), len(keys))
	}
	return p
}

func TestPureFunctions(t *testing.T) {
	t.Run("ShouldContinueRetry", func(t *testing.T) {
		cases := []struct {
			cur, max, empty, maxEmpty int
			want                      bool
		}{
			{0, 15, 0, 5, true},
			{14, 15, 0, 5, true},
			{15, 15, 0, 5, false},
			{16, 15, 0, 5, false},
			{0, 15, 5, 5, false},
			{0, 15, 4, 5, true},
			{0, 15, 0, 0, true},
			{1, 15, 0, 0, true},
			{1, 15, 1, 0, false},
		}
		for _, tc := range cases {
			if got := ShouldContinueRetry(tc.cur, tc.max, tc.empty, tc.maxEmpty); got != tc.want {
				t.Errorf("ShouldContinueRetry(%d,%d,%d,%d) = %v，期望 %v", tc.cur, tc.max, tc.empty, tc.maxEmpty, got, tc.want)
			}
		}
	})

	t.Run("ComputeInterBatchBackoff", func(t *testing.T) {
		if got := ComputeInterBatchBackoff(0); got != 0 {
			t.Fatalf("首批退避 = %v，期望 0", got)
		}
		if got := ComputeInterBatchBackoff(-3); got != 0 {
			t.Fatalf("负数批次的退避 = %v，期望 0", got)
		}
		for i := 1; i <= 10; i++ {
			got := ComputeInterBatchBackoff(i)
			if got < 0 || got > 8 {
				t.Fatalf("第 %d 批退避 = %v，超出 [0,8]", i, got)
			}
		}
	})

	t.Run("NextBatchSize", func(t *testing.T) {
		cases := []struct {
			cur, max, concurrent, want int
		}{
			{0, 5, 3, 3},
			{2, 5, 3, 3},
			{4, 5, 3, 1},
			{5, 5, 3, 0},
			{0, 10, 3, 3},
			{3, 5, 4, 2},
			{9, 10, 5, 1},
		}
		for _, tc := range cases {
			if got := NextBatchSize(tc.cur, tc.max, tc.concurrent); got != tc.want {
				t.Errorf("NextBatchSize(%d,%d,%d) = %d，期望 %d", tc.cur, tc.max, tc.concurrent, got, tc.want)
			}
		}
	})

	t.Run("IncreaseConcurrency", func(t *testing.T) {
		cases := []struct{ cur, by, max, want int }{
			{2, 2, 3, 3},
			{3, 2, 10, 5},
			{0, 1, 5, 1},
			{5, 2, 5, 5},
			{4, 0, 5, 4},
		}
		for _, tc := range cases {
			if got := IncreaseConcurrency(tc.cur, tc.by, tc.max); got != tc.want {
				t.Errorf("IncreaseConcurrency(%d,%d,%d) = %d，期望 %d", tc.cur, tc.by, tc.max, got, tc.want)
			}
		}
	})

	t.Run("DecreaseConcurrency", func(t *testing.T) {
		cases := []struct{ cur, by, want int }{
			{1, 1, 1},
			{0, 3, 1},
			{3, 1, 2},
			{3, 5, 1},
			{10, 3, 7},
			{2, 0, 1}, // decreaseBy<1 按 1 处理
		}
		for _, tc := range cases {
			if got := DecreaseConcurrency(tc.cur, tc.by); got != tc.want {
				t.Errorf("DecreaseConcurrency(%d,%d) = %d，期望 %d", tc.cur, tc.by, got, tc.want)
			}
		}
	})

	t.Run("ReachedEmptyResponseLimit", func(t *testing.T) {
		if !ReachedEmptyResponseLimit(5, 5) || !ReachedEmptyResponseLimit(6, 5) || ReachedEmptyResponseLimit(4, 5) {
			t.Fatal("reached_empty_response_limit 语义不符")
		}
	})
}

func TestNewLoopStateDefaults(t *testing.T) {
	withSettings(t, func(s *config.Settings) {
		s.ConcurrentRequests = 2
		s.MaxConcurrentRequests = 4
		s.MaxRetryNum = 9
		s.MaxEmptyResponses = 4
	})
	st := NewLoopState(nil, "gemini-2.5-pro", "non-stream")
	if st.CurrentConcurrent != 2 {
		t.Fatalf("CurrentConcurrent = %d，期望 2", st.CurrentConcurrent)
	}
	if st.MaxRetryNum != 9 {
		t.Fatalf("MaxRetryNum = %d，期望 9", st.MaxRetryNum)
	}
	if st.EmptyLogRequestType != "non-stream" || st.ConcurrencyRequestType != "non-stream" {
		t.Fatalf("请求类型未继承：%+v", st)
	}
	if st.BackoffFn == nil || !st.AdjustConcurrencyOnFailure {
		t.Fatalf("默认行为未设置：%+v", st)
	}
	if !st.CanContinue() {
		t.Fatal("初始状态应可继续重试")
	}
	st.EmptyResponseCount = 4
	if st.CanContinue() {
		t.Fatal("空响应达到上限后不应继续")
	}
}

func TestNextBatchKeysWithPool(t *testing.T) {
	withSettings(t, func(s *config.Settings) { s.KeyRotationStrategy = "polling" })
	pool := newPool(t, testKey("F"), testKey("G"), testKey("H"))
	st := NewLoopState(pool, "gemini-2.5-pro", "non-stream")
	st.FixedBatchSize = 2

	keys := st.NextBatchKeys(context.Background())
	if len(keys) != 2 {
		t.Fatalf("第一批密钥数 = %d，期望 2", len(keys))
	}
	if keys[0] == keys[1] {
		t.Fatalf("同一批密钥不应重复：%v", keys)
	}
	if st.CurrentTryNum != 2 {
		t.Fatalf("CurrentTryNum = %d，期望 2", st.CurrentTryNum)
	}

	second := st.NextBatchKeys(context.Background())
	if len(second) != 2 || second[0] == second[1] || slices.Contains(keys, second[0]) || second[1] != keys[0] {
		t.Fatal("polling did not continue from the last key and wrap without duplicates")
	}
	if st.CurrentTryNum != 4 {
		t.Fatalf("CurrentTryNum = %d，期望 4", st.CurrentTryNum)
	}
}

func TestNextBatchKeysUsesMaxRetryWindow(t *testing.T) {
	withSettings(t, func(s *config.Settings) { s.KeyRotationStrategy = "polling" })
	pool := newPool(t, testKey("A"), testKey("B"), testKey("C"), testKey("D"), testKey("E"))
	st := NewLoopState(pool, "gemini-2.5-pro", "non-stream")
	st.MaxRetryNum = 5
	st.CurrentConcurrent = 3

	if keys := st.NextBatchKeys(context.Background()); len(keys) != 3 {
		t.Fatalf("批大小 = %d，期望 3", len(keys))
	}
	// 剩余额度只有 1 次，批大小应收缩到 1。
	st.CurrentTryNum = 4
	st.FixedBatchSize = 3
	if keys := st.NextBatchKeys(context.Background()); len(keys) != 1 {
		t.Fatalf("收缩后批大小 = %d，期望 1", len(keys))
	}
	// 额度耗尽后不再返回密钥。
	st.CurrentTryNum = 5
	if keys := st.NextBatchKeys(context.Background()); len(keys) != 0 {
		t.Fatalf("额度耗尽后应返回空，实际 %v", keys)
	}
}

func TestNextBatchKeysFillKeepsStickyKeyAndHonorsConcurrency(t *testing.T) {
	withSettings(t, func(s *config.Settings) {
		s.KeyRotationStrategy = "fill"
		s.ConcurrentRequests = 10
		s.MaxConcurrentRequests = 3
		s.MaxRetryNum = 6
		s.MaxEmptyResponses = 2
	})
	pool := newPool(t, testKey("A"), testKey("B"), testKey("C"), testKey("D"))
	st := NewLoopState(pool, "gemini-2.5-pro", "non-stream")

	// Fill 模式（Python get_available_key 的粘性栈顶）：每批除亲和重试外
	// 只补 1 个新密钥（api_key_selection.py:244-246 的 break 语义），
	// 并发配置在 fill 模式下不扩大批次——这是有意的反风控设计。
	keys := st.NextBatchKeys(t.Context())
	if len(keys) != 1 {
		t.Fatalf("fill batch should hold a single fresh key, got %d", len(keys))
	}
	again := st.NextBatchKeys(t.Context())
	if !slices.Equal(keys, again) {
		t.Fatal("fill did not keep its preferred key and stable batch order")
	}
	// 两次空响应达到上限后停止重试。
	if !st.CanContinue() || !st.RecordBatchFailure(t.Context(), keys, 2, true) || st.CanContinue() {
		t.Fatal("empty-response limit should stop the retry loop")
	}
	// MaxEmptyResponses=0 允许发送请求，第一次空响应后停止重试。
	withSettings(t, func(s *config.Settings) {
		s.KeyRotationStrategy = "fill"
		s.MaxRetryNum = 6
		s.MaxEmptyResponses = 0
	})
	st = NewLoopState(pool, "gemini-2.5-pro", "non-stream")
	keys = st.NextBatchKeys(t.Context())
	if len(keys) != 1 || !st.CanContinue() {
		t.Fatal("zero max-empty-responses should allow the first batch")
	}
	if st.RecordBatchFailure(t.Context(), keys, 0, false) || !st.CanContinue() {
		t.Fatal("an upstream error does not consume the empty-response limit")
	}
	if !st.RecordBatchFailure(t.Context(), keys, 1, true) || st.CanContinue() {
		t.Fatal("zero max-empty-responses should stop after the first empty response")
	}
}

func TestPVPUsesFallbackBudgetOrPinnedKey(t *testing.T) {
	const regularBudget, pinnedBudget = 2, 8
	withSettings(t, func(s *config.Settings) {
		s.PvpMode = true
		s.PvpKey = "missing-selector"
		s.MaxRetryNum = regularBudget
		s.PvpMaxRetries = pinnedBudget
		s.DisabledAPIKeys = ""
	})
	key := testKey("L")
	pool := newPool(t, key, testKey("M"))
	st := NewLoopState(pool, "gemini-2.5-pro", "stream")
	if st.MaxRetryNum != regularBudget || len(st.NextBatchKeys(t.Context())) == 0 {
		t.Fatal("missing PVP selector should fall back to normal rotation and retry budget")
	}
	config.Update(func(s *config.Settings) { s.PvpKey = key })
	st = NewLoopState(pool, "gemini-2.5-pro", "stream")
	if got := st.NextBatchKeys(t.Context()); st.MaxRetryNum != pinnedBudget || !slices.Equal(got, []string{key}) {
		t.Fatal("matched PVP selector should use the pinned key and its budget")
	}
	pool.RecordBlock(key, 403, "permission denied")
	if len(st.NextBatchKeys(t.Context())) != 0 || st.CurrentTryNum != 1 {
		t.Fatal("permanently blocked PVP key should stop without spending another attempt")
	}
}

func TestNextBatchKeysNilPool(t *testing.T) {
	st := NewLoopState(nil, "gemini-2.5-pro", "non-stream")
	st.FixedBatchSize = 2
	if keys := st.NextBatchKeys(context.Background()); keys != nil {
		t.Fatalf("无密钥池时应返回 nil，实际 %v", keys)
	}
}

func TestNextBatchKeysBackoffHonoursContext(t *testing.T) {
	pool := newPool(t, testKey("A"))
	st := NewLoopState(pool, "gemini-2.5-pro", "non-stream")
	st.FailedBatches = 1
	st.BackoffFn = func(int) float64 { return 30 } // 30s，若未响应取消会拖慢测试

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if keys := st.NextBatchKeys(ctx); keys != nil {
		t.Fatalf("上下文取消时应返回 nil，实际 %v", keys)
	}
}

func TestNextBatchKeysZeroBackoffSkipsWait(t *testing.T) {
	withSettings(t, func(s *config.Settings) { s.KeyRotationStrategy = "polling" })
	pool := newPool(t, testKey("A"), testKey("B"))
	st := NewLoopState(pool, "gemini-2.5-pro", "non-stream")
	st.FailedBatches = 1
	st.BackoffFn = func(int) float64 { return 0 }
	st.FixedBatchSize = 1

	keys := st.NextBatchKeys(context.Background())
	if len(keys) != 1 {
		t.Fatalf("退避为 0 时应立即选密钥，实际 %v", keys)
	}
}

func TestRecordBatchFailureEmptyLimit(t *testing.T) {
	withSettings(t, func(s *config.Settings) { s.MaxEmptyResponses = 2 })
	st := NewLoopState(nil, "gemini-2.5-pro", "non-stream")

	if st.RecordBatchFailure(context.Background(), []string{"k"}, 1, true) {
		t.Fatal("1/2 不应触发上限")
	}
	if st.EmptyResponseCount != 1 {
		t.Fatalf("EmptyResponseCount = %d，期望 1", st.EmptyResponseCount)
	}
	if !st.RecordBatchFailure(context.Background(), []string{"k"}, 2, true) {
		t.Fatal("2/2 应触发上限")
	}
	if st.FailedBatches != 2 {
		t.Fatalf("FailedBatches = %d，期望 2", st.FailedBatches)
	}
	// hasEmpty=false 时不应覆盖空响应计数。
	st2 := NewLoopState(nil, "gemini-2.5-pro", "non-stream")
	st2.RecordBatchFailure(context.Background(), []string{"k"}, 0, false)
	if st2.EmptyResponseCount != 0 {
		t.Fatalf("hasEmpty=false 时 EmptyResponseCount = %d", st2.EmptyResponseCount)
	}
}

func TestRecordBatchFailureAdjustsConcurrency(t *testing.T) {
	cases := []struct {
		name     string
		settings func(*config.Settings)
		start    int
		valid    []string
		want     int
	}{
		{
			name:     "default decreases by one",
			settings: func(s *config.Settings) { s.ConcurrentRequests = 3; s.IncreaseConcurrentOnFailure = 0 },
			start:    3,
			valid:    []string{"k"},
			want:     2,
		},
		{
			name:     "decrease floors at one",
			settings: func(s *config.Settings) { s.ConcurrentRequests = 1 },
			start:    1,
			valid:    []string{"k"},
			want:     1,
		},
		{
			name: "increase on failure",
			settings: func(s *config.Settings) {
				s.ConcurrentRequests = 1
				s.IncreaseConcurrentOnFailure = 2
				s.MaxConcurrentRequests = 4
			},
			start: 1,
			valid: []string{"k"},
			want:  3,
		},
		{
			name: "increase capped by max",
			settings: func(s *config.Settings) {
				s.ConcurrentRequests = 2
				s.IncreaseConcurrentOnFailure = 5
				s.MaxConcurrentRequests = 3
			},
			start: 2,
			valid: []string{"k"},
			want:  3,
		},
		{
			name: "empty valid keys leaves concurrency alone",
			settings: func(s *config.Settings) {
				s.ConcurrentRequests = 4
				s.MaxConcurrentRequests = 4
			},
			start: 4,
			valid: nil,
			want:  4,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withSettings(t, tc.settings)
			st := NewLoopState(nil, "gemini-2.5-pro", "non-stream")
			if st.CurrentConcurrent != tc.start {
				t.Fatalf("初始并发 = %d，期望 %d", st.CurrentConcurrent, tc.start)
			}
			if st.RecordBatchFailure(context.Background(), tc.valid, 0, false) {
				t.Fatal("不应触发空响应上限")
			}
			if st.CurrentConcurrent != tc.want {
				t.Fatalf("调整后并发 = %d，期望 %d", st.CurrentConcurrent, tc.want)
			}
		})
	}
}

func TestRecordBatchFailureKeepsAdjustmentDisabled(t *testing.T) {
	st := NewLoopState(nil, "gemini-2.5-pro", "non-stream")
	st.AdjustConcurrencyOnFailure = false
	st.CurrentConcurrent = 5
	st.RecordBatchFailure(context.Background(), []string{"k"}, 0, false)
	if st.CurrentConcurrent != 5 {
		t.Fatalf("关闭调整后并发应保持 5，实际 %d", st.CurrentConcurrent)
	}
}

func TestRecordBatchFailurePreferredKeys(t *testing.T) {
	dead, alive := testKey("A"), testKey("B")
	pool := newPool(t, dead, alive)
	pool.RecordFailureKind(dead, "dead") // 配额耗尽/失效密钥不再亲和重试

	st := NewLoopState(pool, "gemini-2.5-pro", "non-stream")
	if st.RecordBatchFailure(context.Background(), []string{dead, alive}, 0, false) {
		t.Fatal("不应触发空响应上限")
	}
	if len(st.PreferredKeys) != 1 || st.PreferredKeys[0] != alive {
		t.Fatalf("PreferredKeys = %v，期望仅 [alive]", st.PreferredKeys)
	}

	// 全部为 dead 时 PreferredKeys 归零（与 Python `or None` 一致）。
	pool.RecordFailureKind(alive, "quota")
	st2 := NewLoopState(pool, "gemini-2.5-pro", "non-stream")
	st2.RecordBatchFailure(context.Background(), []string{dead, alive}, 0, false)
	if len(st2.PreferredKeys) != 0 {
		t.Fatalf("PreferredKeys = %v，期望为空", st2.PreferredKeys)
	}
}

func TestBuildEmptyLimitResponse(t *testing.T) {
	cases := []struct {
		name     string
		isGemini bool
		stream   bool
		wantCT   string
	}{
		{"openai json", false, false, "application/json"},
		{"openai stream", false, true, "text/event-stream"},
		{"gemini json", true, false, "application/json"},
		{"gemini stream", true, true, "text/event-stream"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, ct, body := BuildEmptyLimitResponse(tc.isGemini, "gemini-2.5-pro", tc.stream)
			if status != 503 || ct != tc.wantCT {
				t.Fatalf("status/ct = %d/%q，期望 503/%q", status, ct, tc.wantCT)
			}
			payload := string(body)
			if tc.stream {
				payload = strings.TrimSuffix(strings.TrimPrefix(payload, "data: "), "\n\n")
			}
			var decoded map[string]any
			if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
				t.Fatalf("响应体不是合法 JSON：%v", err)
			}
			errObj := decoded["error"].(map[string]any)
			if errObj["message"] != EmptyResponseLimitMessage {
				t.Fatalf("message = %v，期望 %q", errObj["message"], EmptyResponseLimitMessage)
			}
		})
	}
}

func TestBuildAllKeysFailedResponse(t *testing.T) {
	status, ct, body := BuildAllKeysFailedResponse(false, "gemini-2.5-pro", false)
	if status != 503 || ct != "application/json" {
		t.Fatalf("status/ct = %d/%q", status, ct)
	}
	if !strings.Contains(string(body), AllKeysFailedContent) {
		t.Fatalf("body 应包含固定文案：%s", body)
	}
}
