# HAJIMI Go 后端

后端使用 Go 1.24 或更新版本，只依赖标准库。发布二进制包含 Vue 管理面板资源。

```bash
make build
make test
PASSWORD='你的访问密码' HOST=127.0.0.1 ./bin/hajimi
```

默认端口为 `7860`。使用 AI Studio 时设置 `GEMINI_API_KEYS`，使用 Vertex 时按 [Vertex 文档](docs/VERTEX.md) 配置。完整部署说明和环境变量示例见 [仓库 README](../README.md) 与 [.env.example](../.env.example)。

- `make ui` 重新构建嵌入资源，首次运行前在 `hajimiUI` 执行 `npm ci`。
- `go test -race ./...` 执行协议、并发、配置及端到端测试。假上游测试无需真实密钥。
- 默认容器构建入口为仓库根目录的 `Dockerfile`，构建上下文为仓库根目录。
- `/openapi.json` 提供 OpenAPI 3.1 契约，`/docs` 和 `/redoc` 提供浏览器文档。两种文档界面从 CDN 加载固定版本的静态资源。
- `./bin/hajimi -vertex-only` 启动独立 Vertex API，生成与模型列表使用 Bearer 形式的 `PASSWORD`。

## 技术文档

- [HTTP 路由与协议](docs/HANDLERS.md)
- [请求编排、重试、缓存](docs/ORCHESTRATOR.md)
- [管理面板 API 与会话](docs/DASHBOARD.md)
- [Vertex AI](docs/VERTEX.md)
- [迁移与兼容性验证](docs/PARITY.md)
