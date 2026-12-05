// 本文件没有直接对应的 Python 源文件：集中放置 Python 语义辅助函数
// （bool/float 的 str() 形态、日志、随机数、JSON 序列化），供其余文件复用。

package vertex

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/logging"
)

// pyBool 返回 Python 的 str(bool) 形态（"True"/"False"），日志文本需要逐字节一致。
func pyBool(v bool) string {
	if v {
		return "True"
	}
	return "False"
}

// pyFloat 返回 Python 的 str(float) 形态：最短往返表示且总是带小数点。
func pyFloat(v float64) string {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

// vertexLog 对应 app.utils.logging.vertex_log(level, message)。
// Python 的 vertex 日志走独立的 vertex_log_manager 并以 request_type="vertex"
// 标注（logging.py:248）；Go 复用默认管理器，但保留 request_type 标签
// （面板显示 “Vertex” 类别，TYPE_LABELS/logging.py:17），格式差异登记在
// PARITY.md 已知差异。
func vertexLog(ctx context.Context, level, message string) {
	logging.Default.Log(ctx, logging.LevelFromString(level), message, "request_type", "vertex")
}

// debugLog/infoLog/warnLog/errorLog 是 vertexLog 的便捷包装。
func debugLog(ctx context.Context, message string) { vertexLog(ctx, "debug", message) }
func infoLog(ctx context.Context, message string)  { vertexLog(ctx, "info", message) }
func warnLog(ctx context.Context, message string)  { vertexLog(ctx, "warning", message) }
func errorLog(ctx context.Context, message string) { vertexLog(ctx, "error", message) }

// randomInt 对应 random.randint(a, b)（闭区间）。
func randomInt(minValue, maxValue int) int {
	if maxValue <= minValue {
		return minValue
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(maxValue-minValue+1)))
	if err != nil {
		return minValue
	}
	return minValue + int(n.Int64())
}

// randomUniform 对应 random.uniform(a, b)。
func randomUniform(minValue, maxValue float64) float64 {
	if maxValue <= minValue {
		return minValue
	}
	const scale = 1 << 53
	n, err := rand.Int(rand.Reader, big.NewInt(scale))
	if err != nil {
		return minValue
	}
	fraction := float64(n.Int64()) / float64(scale)
	return minValue + (maxValue-minValue)*fraction
}

// shuffleStrings 对应 random.shuffle(list[str])。
func shuffleStrings(items []string) {
	for i := len(items) - 1; i > 0; i-- {
		j := randomInt(0, i)
		items[i], items[j] = items[j], items[i]
	}
}

// asFloat 对应 Python 的 float(value)（解析失败时为 0）。
func asFloat(value any) float64 {
	parsed, _ := core.AsFloat(value)
	return parsed
}

// marshalJSON 对应 core.MarshalJSON，失败时退回 "null"（与 json.dumps 的容错不同，
// 但调用点只会传入可序列化的 map/slice）。
func marshalJSON(value any) string {
	data, err := core.MarshalJSON(value)
	if err != nil {
		return "null"
	}
	return string(data)
}

// pyTypeName 对应 Python 的 type(x).__name__（错误信息里要逐字一致）。
func pyTypeName(value any) string {
	switch value.(type) {
	case nil:
		return "NoneType"
	case map[string]any:
		return "dict"
	case []any:
		return "list"
	case string:
		return "str"
	case bool:
		return "bool"
	case int, int64:
		return "int"
	case float64:
		return "float"
	default:
		return fmt.Sprintf("%T", value)
	}
}

// secondsDuration 把秒（浮点）转成 time.Duration。
func secondsDuration(seconds float64) time.Duration {
	return time.Duration(seconds * float64(time.Second))
}
