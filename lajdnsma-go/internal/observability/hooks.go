package observability

import (
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/requestparams"
)

// HTTPScope 保存请求报告和调试抓包使用的 HTTP 元数据。
type HTTPScope struct {
	Type        string
	Method      string
	Path        string
	QueryString string
	Headers     map[string]string
}

func defaultRequestParams(path string) map[string]any {
	return requestparams.DefaultRequestParams(path)
}

func extractClientRequestParams(body map[string]any, path string) map[string]any {
	return requestparams.ExtractClientRequestParams(body, path)
}

func extractRequestObjectParams(request *core.Request) map[string]any {
	return requestparams.ExtractRequestObjectParams(request)
}

func mergeRequestParams(base, updates map[string]any) map[string]any {
	return requestparams.Merge(base, updates)
}

func protocolLabelFromPath(path, sourceProtocol string) string {
	return requestparams.ProtocolLabelFromPathAndSource(path, sourceProtocol)
}

func extractVertexUpstreamParams(generationConfig map[string]any, model, thinkingSource string, prefillFixed bool) map[string]any {
	return requestparams.ExtractVertexUpstreamParams(generationConfig, requestparams.UpstreamOptions{
		Model: model, ThinkingSource: thinkingSource, PrefillFixed: prefillFixed,
	})
}
