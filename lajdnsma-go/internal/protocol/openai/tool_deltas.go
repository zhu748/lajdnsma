// 对应 app/utils/tool_deltas.py：Chat 工具增量在协议专属 SSE 渲染前的归一化。
package openai

import (
	"encoding/json"
	"math"
	"strings"

	"lajdnsma-go/internal/stealth"
)

// ToolState 对应 dataclass _Tool：单个工具调用的累积状态。
type ToolState struct {
	CallID  string
	Name    string
	Pending []string
	Extra   map[string]any
	Started bool
}

// ToolDeltaNormalizer 对应 ToolDeltaNormalizer：保持标识稳定；只在 name 与 ID 都已知前缓冲。
// 零值可直接使用。
type ToolDeltaNormalizer struct {
	// Tools 对应 self.tools：index → 状态。遍历顺序（Finish 的发射顺序）按首次出现顺序。
	Tools map[int]*ToolState

	order []int
}

// Feed 对应 feed(calls)：归一化一批 tool_calls 增量，返回可以立即发射的增量列表。
// 错误文案与 Python 完全一致。
func (n *ToolDeltaNormalizer) Feed(calls []any) ([]map[string]any, error) {
	result := []map[string]any{}
	for position, raw := range calls {
		call, ok := raw.(map[string]any)
		if !ok {
			return nil, &ValueError{Message: "Invalid tool delta"}
		}
		index := position
		if rawIndex, has := call["index"]; has {
			i, valid := toolIndex(rawIndex)
			if !valid {
				return nil, &ValueError{Message: "Invalid tool index"}
			}
			index = i
		}
		tool := n.tool(index)
		function := map[string]any{}
		if rawFunction, has := call["function"]; has && pyTruthy(rawFunction) {
			function, ok = rawFunction.(map[string]any)
			if !ok {
				return nil, &ValueError{Message: "Invalid function delta"}
			}
		}
		callID, name := call["id"], function["name"]
		if pyTruthy(callID) {
			s, isStr := callID.(string)
			if !isStr || (tool.CallID != "" && s != tool.CallID) {
				return nil, &ValueError{Message: "Tool identity changed"}
			}
			tool.CallID = s
		}
		if pyTruthy(name) {
			s, isStr := name.(string)
			if !isStr {
				return nil, &ValueError{Message: "Invalid function name"}
			}
			if tool.Started && s != tool.Name {
				return nil, &ValueError{Message: "Function name changed after arguments started"}
			}
			if s != tool.Name {
				tool.Name += s
			}
		}
		if extra, has := call["extra_content"]; has && extra != nil {
			extraMap, isMap := extra.(map[string]any)
			if !isMap {
				return nil, &ValueError{Message: "Invalid tool metadata"}
			}
			if google, hasGoogle := extraMap["google"]; hasGoogle {
				if _, isMap := google.(map[string]any); !isMap {
					return nil, &ValueError{Message: "Invalid tool metadata"}
				}
			}
			for k, v := range extraMap {
				tool.Extra[k] = v
			}
		}
		arguments, hasArguments := function["arguments"]
		hasArguments = hasArguments && arguments != nil
		if hasArguments {
			s, isStr := arguments.(string)
			if !isStr {
				return nil, &ValueError{Message: "Tool argument deltas must be strings"}
			}
			tool.Pending = append(tool.Pending, s)
		}
		if tool.Name != "" && tool.CallID != "" && (hasArguments || tool.Started) {
			result = append(result, BuildToolCallDelta(index, tool))
		}
	}
	return result, nil
}

// FeedValue 同 Feed，但对应 Python 的 isinstance(calls, list) 检查（tool_calls 为 null 以外的非数组时报错）。
func (n *ToolDeltaNormalizer) FeedValue(calls any) ([]map[string]any, error) {
	list, ok := calls.([]any)
	if !ok {
		return nil, &ValueError{Message: "tool_calls must be an array"}
	}
	return n.Feed(list)
}

// Finish 对应 finish()：流结束时补齐尚未发射的工具调用。
func (n *ToolDeltaNormalizer) Finish() ([]map[string]any, error) {
	result := []map[string]any{}
	for _, index := range n.order {
		tool := n.Tools[index]
		if tool.Name == "" {
			return nil, &ValueError{Message: "Tool call ended without a function name"}
		}
		if !tool.Started {
			if tool.CallID == "" {
				tool.CallID = stealth.GenOpenAIToolCallID("")
			}
			if len(tool.Pending) == 0 {
				tool.Pending = append(tool.Pending, "{}")
			}
			result = append(result, BuildToolCallDelta(index, tool))
		}
	}
	return result, nil
}

// BuildToolCallDelta 对应 _emit：把缓冲的参数增量拼成一条 tool_calls 增量。
// 首次发射（tool.Started 为 false）时附带 id / type / function.name，并标记 started。
func BuildToolCallDelta(index int, tool *ToolState) map[string]any {
	arguments := strings.Join(tool.Pending, "")
	tool.Pending = tool.Pending[:0]
	function := map[string]any{"arguments": arguments}
	delta := map[string]any{"index": index, "function": function}
	if !tool.Started {
		delta["id"] = tool.CallID
		delta["type"] = "function"
		function["name"] = tool.Name
		tool.Started = true
	}
	if len(tool.Extra) > 0 {
		extra := make(map[string]any, len(tool.Extra))
		for k, v := range tool.Extra {
			extra[k] = v
		}
		delta["extra_content"] = extra
	}
	return delta
}

func (n *ToolDeltaNormalizer) tool(index int) *ToolState {
	if n.Tools == nil {
		n.Tools = map[int]*ToolState{}
	}
	tool := n.Tools[index]
	if tool == nil {
		tool = &ToolState{Extra: map[string]any{}}
		n.Tools[index] = tool
		n.order = append(n.order, index)
	}
	return tool
}

// toolIndex 对应 isinstance(index, int) and not isinstance(index, bool) and index >= 0。
// JSON 解析出的数字是 float64，整数值的 float64 视为 int（Python 对 0.0 会报错，此处从宽）。
func toolIndex(v any) (int, bool) {
	var f float64
	switch t := v.(type) {
	case float64:
		f = t
	case int:
		return t, t >= 0
	case int64:
		return int(t), t >= 0
	case json.Number:
		var err error
		f, err = t.Float64()
		if err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	if f != math.Trunc(f) || f < 0 || f > math.MaxInt32 {
		return 0, false
	}
	return int(f), true
}

// ToolCallDeltas 读取事件 delta.tool_calls（[]any 形式）为 []map[string]any，便于适配层消费。
func ToolCallDeltas(v any) []map[string]any {
	items := []map[string]any{}
	for _, raw := range allSlice(v) {
		if m, ok := raw.(map[string]any); ok {
			items = append(items, m)
		}
	}
	return items
}

func allSlice(v any) []any {
	switch t := v.(type) {
	case []any:
		return t
	case []map[string]any:
		out := make([]any, len(t))
		for i, m := range t {
			out[i] = m
		}
		return out
	}
	return nil
}

// toAnySlice 把 []map[string]any 转为通用的 []any（事件内部统一使用 []any）。
func toAnySlice(items []map[string]any) []any {
	out := make([]any, len(items))
	for i, m := range items {
		out[i] = m
	}
	return out
}
