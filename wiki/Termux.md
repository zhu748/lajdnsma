# Termux 部署指南

在 Android 的 Termux 内安装构建工具，然后克隆并编译项目：

```bash
pkg install git golang make
git clone https://github.com/zhu748/lajdnsma
cd lajdnsma
make -C lajdnsma-go build
```

项目需要 Go 1.24 或更新版本。配置所需的环境变量后启动服务：

```bash
export PASSWORD='换成你的访问密码'
export GEMINI_API_KEYS='换成你的 AI Studio 密钥'
HOST=127.0.0.1 ./lajdnsma-go/bin/hajimi
```

如需保存面板设置，将 `ENABLE_STORAGE` 设为 `true` 并把 `STORAGE_DIR` 设为 Termux 内可写的目录。其它设置见 [环境变量示例](../.env.example)。

保持 Termux 会话运行，在手机浏览器访问 `http://127.0.0.1:7860`。在 OpenAI 兼容客户端使用 `http://127.0.0.1:7860/v1` 作为 API 基础地址，用 `PASSWORD` 作为 API 密钥。
