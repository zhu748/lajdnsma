# ============================================================
# 构建说明：
# 1. 两阶段构建：golang 镜像编译静态二进制 → 精简运行镜像。
# 2. 控制台静态资源（index.html + assets/）在构建前通过
#    `make ui` 从 Python 项目复制到 internal/web/templates，
#    再用 go:embed 打进二进制，因此运行镜像不需要任何前端产物。
# 3. 以非 root 用户运行；exec 形式 CMD 保证 SIGTERM 正常传递。
# 4. 不加多进程/多实例：key 冷却表、限流计数、响应缓存、统计
#    全是进程内存态，多副本会让每个 key 的 RPM 配额放大 N 倍并
#    触发上游风控。单进程是架构约束下的正确选择。
# ============================================================

FROM golang:1.24-bookworm AS builder

WORKDIR /src

# 依赖层：先复制 go.mod，代码改动不会让依赖层缓存失效。
COPY go.mod ./
RUN go mod download

COPY . .

ARG BUILD_BRANCH=main
ARG BUILD_COMMIT=
ARG BUILD_REPO=zhu748/lajdnsma
ARG VERSION=1.0.20

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
        -ldflags "-s -w \
            -X main.buildBranch=${BUILD_BRANCH} \
            -X main.buildCommit=${BUILD_COMMIT} \
            -X main.buildRepo=${BUILD_REPO} \
            -X main.buildVersion=${VERSION}" \
        -o /out/hajimi ./cmd/hajimi

FROM debian:bookworm-slim

# ca-certificates：上游 HTTPS 必需；tzdata：TZ 与每日 15:00 定时任务必需。
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/*

ARG BUILD_BRANCH=main
ARG BUILD_COMMIT=
ARG BUILD_REPO=zhu748/lajdnsma
ENV DEPLOY_BRANCH=${BUILD_BRANCH} \
    DEPLOY_COMMIT=${BUILD_COMMIT} \
    DEPLOY_REPO=${BUILD_REPO}

WORKDIR /app
COPY --from=builder /out/hajimi /app/hajimi

RUN useradd --create-home --shell /usr/sbin/nologin appuser \
    && mkdir -p /data/settings/credentials \
    && chown -R appuser:appuser /app /data/settings
USER appuser

ENV PORT=7860
EXPOSE 7860

HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
    CMD ["/app/hajimi", "-healthcheck", "-addr", "http://127.0.0.1:7860/health"]

CMD ["/app/hajimi"]
