# ============================================
# Top1000 生产版 Dockerfile - 多阶段 Scratch 极简镜像
# ============================================
# 优化要点：
# 1. 原生交叉编译（$BUILDPLATFORM -> $TARGETOS/$TARGETARCH），修复 arm64 架构错配并避免 QEMU 模拟
# 2. Go 编译：CGO_ENABLED=0、-trimpath、-buildvcs=false、-ldflags="-s -w -buildid=" + BuildKit 模块/构建缓存
#    未启用 UPX：docker 拉取层经 gzip 压缩后仅约 3.5-3.9MB，且避免每次 30s -healthcheck 重复解压、
#    降低匿名内存占用、提升只读容器与 seccomp/arm64 兼容性
# 3. 前端：Corepack 固定 pnpm 10 + pnpm fetch/install --offline 缓存层 + 仅拷贝只读产物
# 4. 运行时：Scratch + CA 证书 + Asia/Shanghai 时区数据 + 非 root (65532:65532) + 只读权限 + HEALTHCHECK
# ============================================

# 阶段一：交叉编译 Go 后端（在构建机原生架构运行）
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS service-builder
WORKDIR /app

ARG TARGETOS=linux
ARG TARGETARCH=amd64

# 仅复制依赖清单，最大化依赖层缓存
COPY server/go.mod server/go.sum ./
RUN --mount=type=cache,id=go-mod,target=/go/pkg/mod \
    go mod download && go mod verify

# 复制后端源码（*_test.go 等无关文件由 .dockerignore 排除）
COPY server/cmd ./cmd
COPY server/internal ./internal

# 静态编译精简二进制（移除无用的 -a、-installsuffix cgo 和 -extldflags '-static'）
RUN --mount=type=cache,id=go-mod,target=/go/pkg/mod \
    --mount=type=cache,id=go-build-${TARGETOS:-linux}-${TARGETARCH:-amd64},target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS="${TARGETOS:-linux}" GOARCH="${TARGETARCH:-amd64}" \
    go build -trimpath -buildvcs=false \
    -ldflags="-s -w -buildid=" \
    -o /out/main ./cmd/top1000

# 阶段二：构建前端静态资源（产物与平台无关，在构建机原生架构运行）
FROM --platform=$BUILDPLATFORM node:24-alpine AS web-builder
WORKDIR /app/web

ENV PNPM_HOME="/pnpm"
ENV PATH="$PNPM_HOME:$PATH"

# 启用 Node 24 内置 Corepack 并固定 pnpm 版本（匹配 engines >=10.12.4）
RUN corepack enable && corepack prepare pnpm@10.33.4 --activate

# 先复制 lockfile 并预取依赖到 BuildKit cache mount
COPY web/pnpm-lock.yaml ./
RUN --mount=type=cache,id=pnpm,target=/pnpm/store \
    pnpm --store-dir /pnpm/store fetch

# 再复制 package.json 离线安装（非依赖字段变更不会重新下载）
COPY web/package.json ./
RUN --mount=type=cache,id=pnpm,target=/pnpm/store \
    pnpm --store-dir /pnpm/store install --frozen-lockfile --offline --ignore-scripts

# 复制前端源码并构建；设为只读权限供非 root 运行时读取
COPY web ./
RUN pnpm build && \
    find dist -type d -exec chmod 0555 {} + && \
    find dist -type f -exec chmod 0444 {} +

# 阶段三：提取 CA 证书与时区数据，并预先准备正确的目录权限（避免 COPY --chmod 剥离父目录 +x）
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS runtime-assets
RUN apk add --no-cache ca-certificates tzdata && \
    mkdir -p /out/etc/ssl/certs /out/usr/share/zoneinfo/Asia /out/app/data && \
    cp /etc/ssl/certs/ca-certificates.crt /out/etc/ssl/certs/ca-certificates.crt && \
    cp /usr/share/zoneinfo/Asia/Shanghai /out/usr/share/zoneinfo/Asia/Shanghai && \
    find /out/etc /out/usr -type d -exec chmod 0555 {} + && \
    find /out/etc /out/usr -type f -exec chmod 0444 {} + && \
    chmod 0755 /out/app/data

# ============================================
# 最终生产阶段：Scratch 空镜像 + 非 root 运行
# ============================================
FROM scratch
WORKDIR /app

LABEL org.opencontainers.image.title="Top1000 PT资源追踪系统" \
      org.opencontainers.image.description="Go + Vite 多阶段 Scratch 极简镜像" \
      org.opencontainers.image.licenses="MIT"

# CA 证书（HTTPS 请求必需）与上海时区数据（保留目录 0555 +x，确保非 root 可读取 /etc/resolv.conf 与证书/时区）
COPY --from=runtime-assets --chown=0:0 /out/etc /etc
COPY --from=runtime-assets --chown=0:0 /out/usr /usr

# SQLite 数据目录（供非 root 65532:65532 读写数据库与 WAL 文件）
COPY --from=runtime-assets --chown=65532:65532 /out/app/data /app/data

# Go 二进制与前端静态产物（root 所有且只读，运行用户无写权限）
COPY --from=service-builder --chown=0:0 --chmod=0555 /out/main /app/main
COPY --from=web-builder --chown=0:0 /app/web/dist /app/web-dist

# PORT 保留用于兼容声明（服务端当前固定监听 7066）；TZ 依赖上方拷贝的 Shanghai 时区文件
ENV PORT=7066 \
    TZ=Asia/Shanghai \
    SQLITE_PATH=/app/data/top1000.db

EXPOSE 7066

# 与 server/internal/server/server.go 优雅关闭信号一致
STOPSIGNAL SIGTERM

# 使用 distroless 约定非 root UID:GID（Scratch 无需 /etc/passwd）
USER 65532:65532

# 内置轻量健康检查（依赖 cmd/top1000 支持 -healthcheck 参数，请求 127.0.0.1:7066/healthz）
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
    CMD ["/app/main", "-healthcheck"]

ENTRYPOINT ["/app/main"]
