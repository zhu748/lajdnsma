package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/handlers"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/orchestrator"
	"lajdnsma-go/internal/vertex"
)

// NewRuntime 构造编排层 Runtime（对应 init_router 的装配结果），
// 并包装成 handlers.Runtime，避免 handlers 直接依赖 orchestrator。
func NewRuntime(application *App) handlers.Runtime {
	rt := orchestrator.NewRuntime(application.Keys, application.Cache, application.Active, func() []string {
		return orchestratorModels()
	})
	return &chatRuntime{rt: rt}
}

// chatRuntime 把 orchestrator.ChatResult 适配为 handlers.Result。
type chatRuntime struct {
	rt *orchestrator.Runtime
}

func (c *chatRuntime) VerifyUserAgent(r *http.Request) bool {
	return c.rt.VerifyUserAgent(r)
}

func (c *chatRuntime) HandleAistudioChat(ctx context.Context, req *core.Request, httpReq *http.Request) (*handlers.Result, error) {
	result, err := c.rt.HandleAistudioChat(ctx, req, httpReq)
	return adaptResult(result, err)
}

func (c *chatRuntime) HandleVertexChat(ctx context.Context, req *core.Request, httpReq *http.Request) (*handlers.Result, error) {
	result, err := c.rt.HandleVertexChat(ctx, req, httpReq)
	return adaptResult(result, err)
}

func (c *chatRuntime) HandleResponsesRequest(ctx context.Context, payload map[string]any, httpReq *http.Request) (*handlers.Result, error) {
	result, err := c.rt.HandleResponsesRequest(ctx, payload, httpReq)
	return adaptResult(result, err)
}

func (c *chatRuntime) HandleClaudeMessagesRequest(ctx context.Context, payload map[string]any, httpReq *http.Request) (*handlers.Result, error) {
	result, err := c.rt.HandleClaudeMessagesRequest(ctx, payload, httpReq)
	return adaptResult(result, err)
}

// adaptResult 转换编排层结果；编排层返回 nil 结果时给空 200 以便上层不 panic。
func adaptResult(result *orchestrator.ChatResult, err error) (*handlers.Result, error) {
	if err != nil {
		return nil, err
	}
	if result == nil {
		return &handlers.Result{StatusCode: http.StatusOK, ContentType: "application/json"}, nil
	}
	return &handlers.Result{
		StatusCode:  result.StatusCode,
		ContentType: result.ContentType,
		Body:        result.Body,
		Stream:      result.Stream,
	}, nil
}

// vertexManager 是进程级 Vertex 管理器（对应 Python 模块级 app_config/credential_manager）。
var vertexManager = vertex.NewManager()

// NewVertexRuntime 返回 Vertex 直连适配器（实现 handlers.VertexRuntime）。
func NewVertexRuntime() handlers.VertexRuntime {
	return &vertexRuntime{mgr: vertexManager}
}

// VertexManager 暴露管理器（面板更新凭证时需要）。
func VertexManager() *vertex.Manager { return vertexManager }

type vertexRuntime struct {
	mgr *vertex.Manager
}

func (v *vertexRuntime) Enabled() bool { return v.mgr.Enabled() }

func (v *vertexRuntime) ChatCompletions(ctx context.Context, httpReq *http.Request, req *core.Request, apiKey string) (*handlers.Result, error) {
	result, err := v.mgr.ChatCompletions(ctx, httpReq, req, apiKey)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return &handlers.Result{StatusCode: http.StatusOK, ContentType: "application/json"}, nil
	}
	return &handlers.Result{
		StatusCode:  result.StatusCode,
		ContentType: result.ContentType,
		Body:        result.Body,
		Stream:      result.Stream,
	}, nil
}

func (v *vertexRuntime) ListModels(ctx context.Context) (map[string]any, error) {
	return vertex.ListModels(ctx, v.mgr)
}

// InitVertex 对应 init_vertex_ai：加载 Vertex 配置与凭证（失败只记日志，不阻塞启动）。
func InitVertex(ctx context.Context) {
	if err := vertexManager.ReloadConfig(); err != nil {
		logging.Warnf(ctx, fmt.Sprintf("重新加载 Vertex 配置失败: %v", err))
	}
	if err := vertexManager.Init(ctx); err != nil {
		logging.Warnf(ctx, fmt.Sprintf("初始化 Vertex 凭证失败: %v", err))
	}
}

// Shutdown 释放上游连接与后台资源（对应 Python 的 _shutdown）。
func Shutdown(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		vertexManager.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		logging.Warnf(ctx, "关闭 Vertex 客户端池超时")
	}
}

// ApplyBuildInfo 把构建期注入的信息写入环境变量，供 /api/deploy-info 读取
// （Python 版本由 Dockerfile 的 ENV DEPLOY_* 提供）。
func ApplyBuildInfo(branch, commit, repo, version string) {
	setIfNotEmpty("DEPLOY_BRANCH", branch)
	setIfNotEmpty("DEPLOY_COMMIT", commit)
	setIfNotEmpty("DEPLOY_REPO", repo)
	setIfNotEmpty("APP_VERSION", version)
}

func setIfNotEmpty(key, value string) {
	if value != "" && value != "unknown" {
		_ = os.Setenv(key, value)
	}
}

// orchestratorModels 返回可用模型列表（供编排层判断模型是否有效）。
func orchestratorModels() []string {
	if provider := modelProvider; provider != nil {
		return provider()
	}
	return nil
}

// modelProvider 由 main 注入，避免 app 包直接依赖 gemini（保持可测试性）。
var modelProvider func() []string

// SetModelProvider 注入可用模型读取函数。
func SetModelProvider(fn func() []string) { modelProvider = fn }

// CloseStream 关闭流式响应体（测试与适配层使用）。
func CloseStream(stream io.ReadCloser) {
	if stream != nil {
		_ = stream.Close()
	}
}
