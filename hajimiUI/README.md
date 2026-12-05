# hajimiUI

Hajimi 网关的 Web 控制台前端，基于 **Vue 3 + Pinia + Vite 6 + ECharts (tree-shaken)** 构建。

## 目录结构

```text
src/
├── assets/styles/       # 拆分式样式表（tokens / reset / primitives / surfaces / utilities）
├── components/
│   ├── layout/          # 壳层导航（BrandLockup / AppSidebar / AppTopbar / MobileTabbar）
│   ├── ui/              # 通用无业务原语（AppDialog / AppDrawer / AppIcon / PaginationBar / SearchInput / ToggleRow / ModelChipList / ToastHost）
│   └── dashboard/       # 业务面板（概览、请求追踪与抽屉、日志流、调试抓包、密钥池与配置子表单）
├── composables/         # 复用组合函数（导航、轮询、剪贴板、二次确认、按需时钟、配置草稿校验与防并发守卫）
├── services/            # HTTP 鉴权封装、下载导出、数字/时间格式化、生成参数摘要
├── stores/              # Pinia 组合切片（dashboard 门面 + defaults / ui / deploy / telemetry / debugCapture）
└── views/               # LoginView 与 DashboardView
```

## 常用命令

```sh
# 安装依赖
npm install

# 本地开发服务器（热更新）
npm run dev

# 运行前端单测（Vitest + jsdom）
npm test

# 构建生产包并同步至 ../lajdnsma-go/internal/web/templates/
npm run build
```

## 生产构建说明

`npm run build` 会执行 `build.js`：

1. 使用 `vite build` 以 `production` 模式输出到临时目录；
2. 校验产物无开发警告且未破坏线上资源，再原子同步至 `../lajdnsma-go/internal/web/templates/assets/`；
3. 自动清理过期旧哈希文件（除非显式传入 `--keep-old`）；
4. 生成新的 `../lajdnsma-go/internal/web/templates/index.html` 引用最新构建资源。

> **注意**：后端默认直接提供仓库内已提交的 `lajdnsma-go/internal/web/templates/` 静态构建产物。修改 `hajimiUI/src/` 后，请务必执行 `npm run build` 并提交更新后的 `lajdnsma-go/internal/web/templates/`；请勿直接运行裸 `vite build`。
