package observability

import (
	"context"
	"net/http"
	"testing"
)

// 本文件覆盖 observability 的对外语义：上报筛选、结束原因文案、报告初始化、
// 注册表的计数/游标/活跃阶段，以及请求体概要。逐字段对照 Python 的
// app/utils/{request_registry,request_reporting}.py 与 app/observability/payload_inspector.py。

func TestShouldReport(t *testing.T) {
	tests := []struct {
		name  string
		scope HTTPScope
		want  bool
	}{
		{"openai chat", HTTPScope{Type: "http", Method: http.MethodPost, Path: "/v1/chat/completions"}, true},
		{"openai chat bare", HTTPScope{Type: "http", Method: http.MethodPost, Path: "/chat/completions"}, true},
		{"responses", HTTPScope{Type: "http", Method: http.MethodPost, Path: "/v1/responses"}, true},
		{"claude", HTTPScope{Type: "http", Method: http.MethodPost, Path: "/anthropic/v1/messages"}, true},
		{"embeddings", HTTPScope{Type: "http", Method: http.MethodPost, Path: "/v1/embeddings"}, true},
		{"gemini generate", HTTPScope{Type: "http", Method: http.MethodPost, Path: "/v1beta/models/gemini-2.5-flash:generateContent"}, true},
		{"gemini stream", HTTPScope{Type: "http", Method: http.MethodPost, Path: "/gemini/v1beta/models/gemini-2.5-pro:streamGenerateContent"}, true},
		{"vector query", HTTPScope{Type: "http", Method: http.MethodPost, Path: "/api/vector/query"}, true},
		{"vector insert", HTTPScope{Type: "http", Method: http.MethodPost, Path: "/api/vector/insert"}, true},
		{"models list", HTTPScope{Type: "http", Method: http.MethodGet, Path: "/v1beta/models"}, false},
		{"GET chat", HTTPScope{Type: "http", Method: http.MethodGet, Path: "/v1/chat/completions"}, false},
		{"health", HTTPScope{Type: "http", Method: http.MethodGet, Path: "/health"}, false},
		{"models without action", HTTPScope{Type: "http", Method: http.MethodPost, Path: "/v1beta/models/gemini-2.5-flash"}, false},
		{"non http scope", HTTPScope{Type: "ws", Method: http.MethodPost, Path: "/v1/chat/completions"}, false},
		{"dashboard post", HTTPScope{Type: "http", Method: http.MethodPost, Path: "/api/update-config"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShouldReport(tc.scope); got != tc.want {
				t.Fatalf("ShouldReport(%+v) = %v, want %v", tc.scope, got, tc.want)
			}
		})
	}
}

func TestFinishLabels(t *testing.T) {
	cases := map[string]string{
		"stop":            "正常结束",
		"end_turn":        "正常结束",
		"completed":       "正常结束",
		"max_tokens":      "达到输出上限",
		"MAX_TOKENS":      "达到输出上限",
		"tool_calls":      "调用工具",
		"tool_use":        "调用工具",
		"safety":          "安全限制",
		"content_filter":  "内容限制",
		"recitation":      "引用限制",
		"error":           "上游错误",
		"incomplete":      "响应不完整",
		"failed":          "请求失败",
		"totally-unknown": "",
	}
	for reason, want := range cases {
		// Python 侧查表前统一小写（report_emit.go 也这样做）。
		got, ok := FinishLabels[lower(reason)]
		if want == "" {
			if ok {
				t.Fatalf("FinishLabels[%q] = %q, 期望缺失", reason, got)
			}
			continue
		}
		if !ok || got != want {
			t.Fatalf("FinishLabels[%q] = %q/%v, want %q", reason, got, ok, want)
		}
	}
}

func lower(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

func TestNewRequestReport(t *testing.T) {
	r := NewRequestReport("/v1/chat/completions", "")
	if r == nil {
		t.Fatal("nil report")
	}
	if len(r.RequestID()) != 12 {
		t.Fatalf("request id = %q，期望 12 位十六进制", r.RequestID())
	}
	if r.Path() != "/v1/chat/completions" || r.Stage() != "已接收" || r.Source() != "上游" {
		t.Fatalf("path/stage/source = %q/%q/%q", r.Path(), r.Stage(), r.Source())
	}
	if r.Generation() != -1 {
		t.Fatalf("generation = %d，未登记时应为 -1", r.Generation())
	}
	rid, path, model, attemptID := r.LogContext()
	if rid != r.RequestID() || path != "/v1/chat/completions" || model != "" || attemptID != "" {
		t.Fatalf("LogContext = %q/%q/%q/%q", rid, path, model, attemptID)
	}

	// Gemini 原生路径从 /models/ 段取模型名（去掉 :action 后缀）。
	g := NewRequestReport("/v1beta/models/gemini-2.5-flash:generateContent", "")
	if g.Model() != "gemini-2.5-flash" {
		t.Fatalf("model = %q", g.Model())
	}

	// 显式传入协议时写入 params["protocol"]。
	p := NewRequestReport("/v1/messages", "claude")
	if got := p.Params()["protocol"]; got == nil || got == "" {
		t.Fatalf("params[protocol] = %v", got)
	}
}

func TestRegistryStartFinishSnapshot(t *testing.T) {
	reg := NewRegistry(10)
	report := NewRequestReport("/v1/chat/completions", "")
	reg.Start(report)
	if report.Generation() != reg.Generation() {
		t.Fatalf("generation = %d，期望 %d", report.Generation(), reg.Generation())
	}

	snap := reg.Snapshot(0)
	if snap.ActiveCount != 1 || len(snap.Requests) != 1 {
		t.Fatalf("active = %d requests = %d", snap.ActiveCount, len(snap.Requests))
	}
	if snap.Cursor != 0 || snap.Gap {
		t.Fatalf("cursor = %d gap = %v，尚无完成请求时都应为 0/false", snap.Cursor, snap.Gap)
	}
	// 时间序列固定 31 个点（当前分钟 + 前 30 分钟）。
	if len(snap.TimeSeries) != 31 {
		t.Fatalf("time_series = %d，期望 31", len(snap.TimeSeries))
	}
	if snap.InstanceID == "" || snap.Scope == "" {
		t.Fatalf("instance_id/scope 为空: %+v", snap)
	}

	reg.Finish(report, map[string]any{"outcome": "成功", "source": "上游"})
	snap = reg.Snapshot(0)
	if snap.ActiveCount != 0 {
		t.Fatalf("finish 后 active = %d", snap.ActiveCount)
	}
	if snap.Cursor != 1 || len(snap.Requests) != 1 {
		t.Fatalf("cursor = %d requests = %d", snap.Cursor, len(snap.Requests))
	}
	if got := snap.Counts["成功"]; got != 1 {
		t.Fatalf("counts[成功] = %d", got)
	}
	if got := snap.Counts["received"]; got != 1 {
		t.Fatalf("counts[received] = %d", got)
	}
	if got := snap.Counts["completed"]; got != 1 {
		t.Fatalf("counts[completed] = %d", got)
	}
	// 只有「上游」来源才累加 token。
	if got := snap.Tokens["total"]; got != 0 {
		t.Fatalf("tokens[total] = %d（无 usage 时应为 0）", got)
	}
	if seq, _ := snap.Requests[0]["sequence"].(int64); seq != 1 {
		t.Fatalf("sequence = %v", snap.Requests[0]["sequence"])
	}

	// after=1 时不再返回已消费的请求。
	if got := reg.Snapshot(1); len(got.Requests) != 0 {
		t.Fatalf("after=1 requests = %d", len(got.Requests))
	}
	if got := reg.SnapshotForInstance(1, "previous-process"); len(got.Requests) != 1 {
		t.Fatalf("foreign cursor replay returned %d requests, want 1", len(got.Requests))
	}
	// after 大于游标时归零重放（对应 Python 的 `if after > sequence: after = 0`）。
	if got := reg.Snapshot(99); len(got.Requests) != 1 {
		t.Fatalf("after=99 requests = %d，应归零重放", len(got.Requests))
	}
}

func TestRegistryResetAndClearHistory(t *testing.T) {
	reg := NewRegistry(10)
	report := NewRequestReport("/v1/responses", "")
	reg.Start(report)
	reg.Finish(report, map[string]any{"outcome": "失败", "source": "上游", "usage": TokenUsage{}.ToMap()})
	before := reg.Generation()
	reg.Reset()
	if reg.Generation() != before+1 {
		t.Fatalf("generation = %d，Reset 后应 +1", reg.Generation())
	}
	// Python reset() 只清计数/Token/时间序列，不清历史记录；DailyReset 才额外调用 clear_history()。
	snap := reg.Snapshot(0)
	if len(snap.Requests) != 1 || snap.Cursor != 1 {
		t.Fatalf("Reset 后 requests = %d cursor = %d（历史应保留）", len(snap.Requests), snap.Cursor)
	}
	if got := snap.Counts["失败"]; got != 0 {
		t.Fatalf("Reset 后 counts[失败] = %d，应清零", got)
	}
	reg.ClearHistory()
	if got := reg.Snapshot(0); len(got.Requests) != 0 {
		t.Fatalf("ClearHistory 后 requests = %d", len(got.Requests))
	}
	cleared := reg.Snapshot(snap.Cursor)
	if !cleared.HistoryReset || cleared.Gap || cleared.Cursor != snap.Cursor || len(cleared.Requests) != 0 {
		t.Fatalf("incremental snapshot after history clear = %+v", cleared)
	}
}

func TestRecordResponseUsage(t *testing.T) {
	reg := NewRegistry(10)
	report := NewRequestReport("/v1/chat/completions", "")
	report.registry = reg
	reg.Start(report)

	// 无 usage 元数据时不应 panic，也不应产生 token 计数。
	RecordResponseUsage(context.Background(), nil)
	RecordResponseUsage(WithReport(context.Background(), report), map[string]any{
		"promptTokenCount":     float64(11),
		"candidatesTokenCount": float64(7),
		"totalTokenCount":      float64(18),
	})
	if got := report.Usage().TotalTokens; got == nil || *got != 18 {
		t.Fatalf("report usage total = %v，期望 18", got)
	}

	// 注册表的 token 统计来自结束记录里的 usage（与 Python finish() 一致）。
	reg.Finish(report, map[string]any{"outcome": "成功", "source": "上游", "usage": report.Usage().ToMap()})
	snap := reg.Snapshot(0)
	if got := snap.Tokens["total_tokens"]; got != 18 {
		t.Fatalf("tokens[total_tokens] = %d，期望 18（%+v）", got, snap.Tokens)
	}
	if got := snap.Tokens["input_tokens"]; got != 11 {
		t.Fatalf("tokens[input_tokens] = %d，期望 11（%+v）", got, snap.Tokens)
	}
	if got := snap.Counts["usage_known"]; got != 1 {
		t.Fatalf("counts[usage_known] = %d", got)
	}
}

func TestInspectAnthropicStreamEvents(t *testing.T) {
	start := InspectPayload(map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":    "msg_1",
			"role":  "assistant",
			"model": "claude-3-5-sonnet",
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 1},
		},
	}, true)
	if start.Model != "claude-3-5-sonnet" {
		t.Fatalf("message_start 未提取 model：%q", start.Model)
	}
	if start.Tokens["input_tokens"] != 10 {
		t.Fatalf("message_start 未提取 input tokens：%d", start.Tokens["input_tokens"])
	}

	delta := InspectPayload(map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": "end_turn"},
	}, true)
	if delta.FinishReason != "end_turn" {
		t.Fatalf("message_delta 未提取 stop_reason：%q", delta.FinishReason)
	}
}

// TestInspectResponsesIncompleteDetails：Responses 对象的 incomplete_details.reason
// 应成为结束原因（曾因双重取键恒为空而落入 status 分支）。
func TestInspectResponsesIncompleteDetails(t *testing.T) {
	obs := InspectPayload(map[string]any{
		"object":             "response",
		"status":             "incomplete",
		"incomplete_details": map[string]any{"reason": "max_output_tokens"},
	}, false)
	if obs.FinishReason != "max_output_tokens" {
		t.Fatalf("incomplete_details.reason 未成为结束原因：%q", obs.FinishReason)
	}
}

func TestRegistryHistoryWrapPreservesOrderAndCursor(t *testing.T) {
	reg := NewRegistry(3)
	finish := func() {
		report := NewRequestReport("/v1/chat/completions", "")
		reg.Start(report)
		reg.Finish(report, map[string]any{"outcome": "成功"})
	}
	for range 6 {
		finish()
	}
	snap := reg.Snapshot(1)
	if !snap.Gap || snap.Cursor != 6 || len(snap.Requests) != 3 {
		t.Fatalf("snapshot after wrap: cursor=%d gap=%v reports=%v", snap.Cursor, snap.Gap, snap.Requests)
	}
	for i, record := range snap.Requests {
		if record["sequence"] != int64(6-i) {
			t.Fatalf("history order = %v", snap.Requests)
		}
	}
	snap = reg.Snapshot(4)
	if snap.Gap || len(snap.Requests) != 2 {
		t.Fatalf("snapshot after 4: gap=%v reports=%v", snap.Gap, snap.Requests)
	}
	reg.ClearHistory()
	finish()
	if snap := reg.Snapshot(6); snap.Gap || !snap.HistoryReset || len(snap.Requests) != 1 || snap.Requests[0]["sequence"] != int64(7) {
		t.Fatalf("snapshot after clear: gap=%v reset=%v reports=%v", snap.Gap, snap.HistoryReset, snap.Requests)
	}
	if snap := reg.Snapshot(7); snap.HistoryReset || len(snap.Requests) != 0 {
		t.Fatal("the new cursor still reports cleared history")
	}
}

func TestRegistrySnapshotDuringStageChanges(t *testing.T) {
	reg := NewRegistry(4)
	report := NewRequestReport("/v1/chat/completions", "")
	reg.Start(report)

	started := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 500 {
			report.mu.Lock()
			if i%2 == 0 {
				report.stage = "等待上游"
			} else {
				report.stage = "正在输出"
			}
			report.mu.Unlock()
			if i == 0 {
				close(started)
			}
		}
	}()
	<-started
	defer func() { <-done }()
	for range 500 {
		snapshot := reg.Snapshot(0)
		if len(snapshot.Requests) != 1 {
			t.Fatalf("snapshot has %d requests", len(snapshot.Requests))
		}
		stage := snapshot.Requests[0]["stage"]
		if stage == "等待上游" && snapshot.WaitingCount != 1 ||
			stage == "正在输出" && snapshot.StreamingCount != 1 {
			t.Fatalf("stage %q and counters waiting=%d streaming=%d disagree",
				stage, snapshot.WaitingCount, snapshot.StreamingCount)
		}
	}
}
