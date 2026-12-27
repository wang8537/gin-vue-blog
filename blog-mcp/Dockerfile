# 多架构构建: 在构建机架构上跑 Go 编译器, 把 GOOS/GOARCH 指向目标平台
FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS builder
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/blog-mcp ./cmd/blog-mcp

FROM alpine:3.25
RUN apk add --no-cache ca-certificates && mkdir -p /data
COPY --from=builder /out/blog-mcp /usr/local/bin/blog-mcp

# 容器内默认以 HTTP 传输监听所有网卡; 工具启停状态写到挂载的 /data 持久化
ENV BLOG_MCP_TRANSPORT=http \
    BLOG_MCP_LISTEN=0.0.0.0:18960 \
    BLOG_MCP_STATE_FILE=/data/blog-mcp-state.json
VOLUME ["/data"]
EXPOSE 18960

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 CMD wget -qO- http://127.0.0.1:18960/healthz > /dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/blog-mcp"]
