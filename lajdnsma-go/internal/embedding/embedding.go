// Package embedding 对应 app/services/embedding.py 与 app/api/embedding_handlers.py：
// Gemini batchEmbedContents 客户端，以及 /v1/embeddings、/api/vector/query、/api/vector/insert 的业务逻辑。
package embedding

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/httpx"
	"lajdnsma-go/internal/keypool"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/observability"
	"lajdnsma-go/internal/redact"
	"lajdnsma-go/internal/stealth"
	"lajdnsma-go/internal/upstreamerr"
)

// BaseURL 与 app/services/embedding.py 中的上游地址一致；测试可覆盖。
var BaseURL = "https://generativelanguage.googleapis.com"

// MaxVectorInsertItems 对应 MAX_VECTOR_INSERT_ITEMS：防止内存与上游配额被滥用。
const MaxVectorInsertItems = 100

// EmbeddingRequest 对应 app/models/schemas.EmbeddingRequest。
type EmbeddingRequest struct {
	Input          any // string 或 []string
	Model          string
	EncodingFormat string // "float"（默认）或 "base64"
}

// Inputs 把 input 统一成切片（Python: isinstance(request.input, str) → [input]）。
func (r *EmbeddingRequest) Inputs() []string {
	switch v := r.Input.(type) {
	case string:
		return []string{v}
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// EmbeddingData 对应 EmbeddingData。
type EmbeddingData struct {
	Object    string `json:"object"`
	Embedding any    `json:"embedding"`
	Index     int    `json:"index"`
}

// EmbeddingResponse 对应 EmbeddingResponse。
type EmbeddingResponse struct {
	Object string          `json:"object"`
	Data   []EmbeddingData `json:"data"`
	Model  string          `json:"model"`
	Usage  core.Usage      `json:"usage"`
}

// ValidationError 对应 FastAPI 的 422 校验失败（detail 为 pydantic 错误数组）。
type ValidationError struct {
	Detail []map[string]any
}

func (e *ValidationError) Error() string {
	parts := make([]string, 0, len(e.Detail))
	for _, item := range e.Detail {
		parts = append(parts, fmt.Sprintf("%v: %v", item["loc"], item["msg"]))
	}
	return strings.Join(parts, "; ")
}

// RequestError 对应 HTTPException(status_code, detail)。
type RequestError struct {
	StatusCode int
	Detail     string
}

func (e *RequestError) Error() string { return e.Detail }

// ParseEmbeddingRequest 对应 FastAPI 对 EmbeddingRequest 的解析与校验。
func ParseEmbeddingRequest(payload map[string]any) (*EmbeddingRequest, error) {
	var errs []map[string]any
	add := func(kind, field, msg string, input any) {
		errs = append(errs, map[string]any{
			"type":  kind,
			"loc":   []any{"body", field},
			"msg":   msg,
			"input": input,
		})
	}

	request := &EmbeddingRequest{EncodingFormat: "float"}

	addTooShort := func(value any) {
		errs = append(errs, map[string]any{
			"type":  "too_short",
			"loc":   []any{"body", "input"},
			"msg":   "Value should have at least 1 item after validation, not 0",
			"input": value,
			"ctx": map[string]any{
				"field_type":    "Value",
				"min_length":    1,
				"actual_length": 0,
			},
		})
	}

	// input: str | list[str]，min_length=1（pydantic 2.14.3 实测错误形状）
	input := payload["input"]
	switch value := input.(type) {
	case nil:
		if _, has := payload["input"]; !has {
			add("missing", "input", "Field required", withoutKey(payload, "input"))
		} else {
			// 显式 null：Union 两分支各报一条（string_type + list_type）。
			errs = append(errs,
				map[string]any{"type": "string_type", "loc": []any{"body", "input", "str"},
					"msg": "Input should be a valid string", "input": input},
				map[string]any{"type": "list_type", "loc": []any{"body", "input", "list[str]"},
					"msg": "Input should be a valid list", "input": input},
			)
		}
	case string:
		// Union[str, List[str]] 的长度约束：pydantic 对两个分支都用同一文案（field_type 为 Value）。
		if len([]rune(value)) < 1 {
			addTooShort(value)
		}
		request.Input = value
	case []any:
		if len(value) < 1 {
			addTooShort(value)
		}
		strBranchReported := false
		for i, item := range value {
			if _, ok := item.(string); !ok {
				// pydantic smart-union：str 分支只报一条（以整个列表为
				// input），list[str] 分支逐元素定位。
				if !strBranchReported {
					strBranchReported = true
					errs = append(errs, map[string]any{
						"type": "string_type", "loc": []any{"body", "input", "str"},
						"msg": "Input should be a valid string", "input": value,
					})
				}
				errs = append(errs, map[string]any{
					"type": "string_type", "loc": []any{"body", "input", "list[str]", i},
					"msg": "Input should be a valid string", "input": item,
				})
			}
		}
		request.Input = value
	default:
		// 非 str 非 list：Union 两分支各报一条。
		errs = append(errs,
			map[string]any{"type": "string_type", "loc": []any{"body", "input", "str"},
				"msg": "Input should be a valid string", "input": input},
			map[string]any{"type": "list_type", "loc": []any{"body", "input", "list[str]"},
				"msg": "Input should be a valid list", "input": input},
		)
	}

	// model: str（必填）
	if model, ok := payload["model"]; !ok {
		add("missing", "model", "Field required", withoutKey(payload, "model"))
	} else if text, isStr := model.(string); !isStr {
		add("string_type", "model", "Input should be a valid string", model)
	} else {
		request.Model = text
	}

	// encoding_format: Literal["float", "base64"] = "float"
	// 显式 null 同样报 literal_error（pydantic 实测：None 不匹配字面量）。
	if raw, ok := payload["encoding_format"]; ok {
		text, isStr := raw.(string)
		if !isStr || (text != "float" && text != "base64") {
			errs = append(errs, map[string]any{
				"type": "literal_error", "loc": []any{"body", "encoding_format"},
				"msg": "Input should be 'float' or 'base64'", "input": raw,
				"ctx": map[string]any{"expected": "'float' or 'base64'"},
			})
		} else {
			request.EncodingFormat = text
		}
	}

	if len(errs) > 0 {
		return nil, &ValidationError{Detail: errs}
	}
	return request, nil
}

// Client 对应 EmbeddingClient。
type Client struct {
	APIKey string
}

// NewClient 对应 EmbeddingClient(api_key)。
func NewClient(apiKey string) *Client { return &Client{APIKey: apiKey} }

// CreateEmbeddings 对应 EmbeddingClient.create_embeddings（batchEmbedContents）。
func (c *Client) CreateEmbeddings(ctx context.Context, request *EmbeddingRequest) (_ *EmbeddingResponse, err error) {
	modelName := strings.TrimPrefix(request.Model, "models/")

	target := fmt.Sprintf("%s/v1beta/models/%s:batchEmbedContents", BaseURL, url.PathEscape(modelName))
	headers := stealth.EmbeddingHeaders()
	headers["x-goog-api-key"] = c.APIKey

	inputs := request.Inputs()

	requests := make([]any, 0, len(inputs))
	for _, text := range inputs {
		requests = append(requests, map[string]any{
			"model": "models/" + modelName,
			"content": map[string]any{
				"parts": []any{map[string]any{"text": text}},
			},
		})
	}
	data := map[string]any{"requests": requests}

	ctx, attempt := observability.BeginUpstream(ctx, "AI Studio", modelName, c.APIKey, false)
	defer func() { attempt.Finish(ctx, err) }()
	logging.Default.Log(ctx, logging.Info, "向量生成请求开始", "key", redact.KeyID(c.APIKey), "model", modelName)
	observability.RecordRequestParams(ctx, map[string]any{
		"protocol":        "Embedding",
		"message_count":   len(inputs),
		"response_format": request.EncodingFormat,
	})
	observability.RecordUpstreamRequest(ctx, "POST", target, headers, data)

	httpReq, err := httpx.NewJSONRequest(ctx, http.MethodPost, target, data, headers)
	if err != nil {
		return nil, err
	}
	resp, err := httpx.Do(ctx, httpReq, 60*time.Second)
	if err != nil {
		return nil, err
	}
	observability.RecordHTTPResponseMeta(ctx, resp)
	if resp.StatusCode != http.StatusOK {
		body, _ := httpx.ReadAllLimit(resp, 1<<20)
		observability.RecordHTTPResponseError(ctx, resp, body)
		return nil, &UpstreamStatusError{StatusCode: resp.StatusCode, Body: body}
	}
	body, err := httpx.ReadAll(resp)
	if err != nil {
		return nil, err
	}

	var responseJSON map[string]any
	if err := json.Unmarshal(body, &responseJSON); err != nil {
		return nil, err
	}
	observability.RecordUpstreamResponseBody(ctx, responseJSON, false)
	if failure := upstreamerr.FromGooglePayload(responseJSON); failure != nil {
		return nil, &UpstreamStatusError{StatusCode: failure.StatusCode, Body: failure.Body}
	}

	embeddings, _ := responseJSON["embeddings"].([]any)
	if len(embeddings) != len(inputs) {
		return nil, fmt.Errorf("Upstream returned an unexpected number of embeddings")
	}
	embeddingData := make([]EmbeddingData, 0, len(embeddings))
	base64Format := request.EncodingFormat == "base64"
	for i, item := range embeddings {
		itemMap, _ := item.(map[string]any)
		values, _ := itemMap["values"].([]any)
		if len(values) == 0 {
			return nil, fmt.Errorf("upstream embedding %d has no values", i)
		}
		var embedding any = values
		if base64Format {
			encoded, err := encodeBase64Float32(values)
			if err != nil {
				return nil, fmt.Errorf("upstream embedding %d: %w", i, err)
			}
			embedding = encoded
		} else {
			for _, value := range values {
				if _, ok := value.(float64); !ok {
					return nil, fmt.Errorf("upstream embedding %d has a non-numeric value", i)
				}
			}
		}
		embeddingData = append(embeddingData, EmbeddingData{
			Object:    "embedding",
			Embedding: embedding,
			Index:     i,
		})
	}
	logging.Default.Log(ctx, logging.Info, fmt.Sprintf("向量生成请求完成，返回 %d 个向量", len(embeddings)),
		"key", redact.KeyID(c.APIKey), "model", modelName)

	// Gemini 不返回 embedding 的 token 用量，保持与 Python 相同的零值。
	return &EmbeddingResponse{
		Object: "list",
		Data:   embeddingData,
		Model:  modelName,
		Usage:  core.Usage{PromptTokens: 0, CompletionTokens: 0, TotalTokens: 0},
	}, nil
}

// UpstreamStatusError 表示上游返回非 200。
type UpstreamStatusError struct {
	StatusCode int
	Body       []byte
}

func (e *UpstreamStatusError) Error() string {
	return fmt.Sprintf("upstream status %d", e.StatusCode)
}

func (e *UpstreamStatusError) Code() int { return e.StatusCode }

// encodeBase64Float32 对应 base64.b64encode(struct.pack(f"<{n}f", *values))。
func encodeBase64Float32(values []any) (string, error) {
	buf := make([]byte, 4*len(values))
	for i, value := range values {
		f, ok := value.(float64)
		n := float32(f)
		if !ok || math.IsInf(float64(n), 0) {
			return "", fmt.Errorf("component %d is not a finite float32", i)
		}
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(n))
	}
	return base64.StdEncoding.EncodeToString(buf), nil
}

// vectorBody 对应 _vector_body：请求体必须是含非空 model 的 JSON 对象。
func vectorBody(payload map[string]any) error {
	if payload == nil {
		return &RequestError{StatusCode: http.StatusBadRequest, Detail: "请求正文必须是 JSON 对象"}
	}
	model, isStr := payload["model"].(string)
	if !isStr || strings.TrimSpace(model) == "" {
		return &RequestError{StatusCode: http.StatusBadRequest, Detail: "缺少有效的 model 参数"}
	}
	return nil
}

// HandleVectorQuery 对应 handle_vector_query。
func HandleVectorQuery(ctx context.Context, payload map[string]any, keys *keypool.Pool) (map[string]any, error) {
	logging.Default.Log(ctx, logging.Info, "收到向量查询请求")
	if err := vectorBody(payload); err != nil {
		return nil, err
	}
	searchText, _ := payload["searchText"].(string)
	model, _ := payload["model"].(string)

	if strings.TrimSpace(searchText) == "" {
		return nil, &RequestError{StatusCode: http.StatusBadRequest, Detail: "searchText 必须是非空字符串"}
	}
	apiKey, ok := keys.GetAvailableKey()
	if !ok || apiKey == "" {
		return nil, &RequestError{StatusCode: http.StatusUnauthorized, Detail: "没有可用的 API 密钥"}
	}

	embeddingResponse, err := NewClient(apiKey).CreateEmbeddings(ctx, &EmbeddingRequest{Input: searchText, Model: model})
	if err != nil {
		return nil, err
	}

	items := make([]any, 0, len(embeddingResponse.Data))
	similarities := make([]any, 0, len(embeddingResponse.Data))
	for _, data := range embeddingResponse.Data {
		items = append(items, map[string]any{
			"text":     "",
			"score":    0,
			"metadata": map[string]any{"embedding": data.Embedding},
		})
		similarities = append(similarities, 0)
	}

	return map[string]any{
		"hashes":       []any{},
		"metadata":     []any{},
		"items":        items,
		"similarities": similarities,
	}, nil
}

// HandleVectorInsert 对应 handle_vector_insert。
func HandleVectorInsert(ctx context.Context, payload map[string]any, keys *keypool.Pool) (map[string]any, error) {
	logging.Default.Log(ctx, logging.Info, "收到向量写入请求")
	if err := vectorBody(payload); err != nil {
		return nil, err
	}
	items, _ := payload["items"].([]any)
	model, _ := payload["model"].(string)

	if items == nil || len(items) < 1 || len(items) > MaxVectorInsertItems {
		return nil, &RequestError{
			StatusCode: http.StatusBadRequest,
			Detail:     fmt.Sprintf("items 必须包含 1 至 %d 个对象", MaxVectorInsertItems),
		}
	}
	for _, item := range items {
		itemMap, isMap := item.(map[string]any)
		if !isMap {
			return nil, &RequestError{StatusCode: http.StatusBadRequest, Detail: "每个写入对象都必须包含非空的 text 字符串"}
		}
		text, isStr := itemMap["text"].(string)
		if !isStr || strings.TrimSpace(text) == "" {
			return nil, &RequestError{StatusCode: http.StatusBadRequest, Detail: "每个写入对象都必须包含非空的 text 字符串"}
		}
	}

	apiKey, ok := keys.GetAvailableKey()
	if !ok || apiKey == "" {
		return nil, &RequestError{StatusCode: http.StatusUnauthorized, Detail: "没有可用的 API 密钥"}
	}

	texts := make([]string, 0, len(items))
	for _, item := range items {
		itemMap, _ := item.(map[string]any)
		text, _ := itemMap["text"].(string)
		texts = append(texts, text)
	}
	if _, err := NewClient(apiKey).CreateEmbeddings(ctx, &EmbeddingRequest{Input: texts, Model: model}); err != nil {
		return nil, err
	}
	return map[string]any{"success": true}, nil
}

// ErrorBody 把 embedding 包的错误转成 HTTP 状态码与响应体（与 Python 的 HTTPException 一致）。
func ErrorBody(err error) (int, map[string]any) {
	return ErrorBodyWith(err, "An unexpected error occurred. Please try again later.")
}

// ErrorBodyWith 同 ErrorBody，但未预期错误使用端点各自的兜底文案
// （embedding_routes.py:49-50/84-85/116-117：“An unexpected error occurred” /
// “…during vector query” / “…during vector insert”）。
func ErrorBodyWith(err error, serverErr string) (int, map[string]any) {
	switch e := err.(type) {
	case *RequestError:
		return e.StatusCode, map[string]any{"detail": e.Detail}
	case *ValidationError:
		return http.StatusUnprocessableEntity, map[string]any{"detail": e.Detail}
	case *UpstreamStatusError:
		return http.StatusInternalServerError, map[string]any{"detail": serverErr}
	}
	return http.StatusInternalServerError, map[string]any{"detail": serverErr}
}

// withoutKey 返回去掉某个键后的请求体副本：pydantic 的 missing 错误以“去掉缺失字段的对象”作为 input。
func withoutKey(payload map[string]any, key string) map[string]any {
	out := make(map[string]any, len(payload))
	for k, v := range payload {
		if k != key {
			out[k] = v
		}
	}
	return out
}
