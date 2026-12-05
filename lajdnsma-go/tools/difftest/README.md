# Python / Go 差分验证

这里存放把 Go 实现（`lajdnsma-go/`）与原始 Python 实现（`app/`）逐请求对比的工具。它不参与构建，也不在 CI 里运行。

## 原理

1. `fake_upstream.py` 在本地启动一个假的 Gemini 上游：`/v1beta/models`、`:generateContent`、`:streamGenerateContent?alt=sse`、`:batchEmbedContents`，并记录收到的每个请求。
2. `run_python.py` 启动原始 Python 应用，在传输层把 `generativelanguage.googleapis.com` 重定向到假上游（Python 版没有覆盖上游地址的配置项）。
3. Go 版通过环境变量 `GEMINI_BASE_URL` / `EMBEDDING_BASE_URL`（仅测试用途）指向同一个假上游。
4. `harness.py` 依次向两边发送同一批请求（OpenAI、Claude、Responses、Gemini 原生、模型列表、向量接口、鉴权与非法请求体等），比较：
   - 状态码与 `Content-Type`；
   - 归一化后的响应体（JSON 按键排序；SSE 按事件逐帧比较）；
   - 两边实际发往上游的请求（方法、路径、请求头、请求体）。

随机 ID、时间戳以及与运行环境相关的 `User-Agent` 在比较前会被归一化。

## 运行

```bash
cd lajdnsma-go
make build                      # 生成 bin/hajimi
python3 tools/difftest/harness.py            # 全部用例
python3 tools/difftest/harness.py openai_basic claude_stream   # 只跑指定用例
```

需要仓库根目录下存在 Python 项目的虚拟环境（`.venv`，见根目录 README 的安装步骤）。可用环境变量 `REPO_ROOT`、`GO_BIN`、`PYTHON`、`DIFF_OUT` 覆盖默认路径。日志与 `report.json` 写入 `DIFF_OUT` 指定的目录（缺省为临时目录）。

退出码为 0 表示全部用例一致；有不一致的用例时会打印第一处差异的路径。
