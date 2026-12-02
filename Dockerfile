# Lumibox 容器镜像。
#   docker build -t lumibox --build-arg VERSION=0.1.0 .
# 多架构：docker buildx build --platform linux/amd64,linux/arm64 -t lumibox .
# 最终镜像只有一个静态二进制、CA 证书和空的 /data、/tmp，以非 root 用户运行。

# ---- 前端 ----
FROM --platform=$BUILDPLATFORM node:24-bookworm AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# ---- 后端 ----
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
# 发布公钥（base64，见 tools/relsign）。不提供时镜像只能检查更新，不能升级。
ARG UPDATE_KEY=
# 发布仓库（owner/name），检查更新时去它的发布页找新版本；不提供时用 tsienwan/lumibox。
ARG UPDATE_REPO=
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION} -X main.updateKey=${UPDATE_KEY} -X main.updateRepo=${UPDATE_REPO}" -o /out/lumibox ./cmd/lumibox
# scratch 里没法建目录，在这里准备好空目录；权限在下面 COPY 时设置（COPY 不保留目录本身的权限）。
RUN mkdir -p /out/data /out/tmp

# ---- 运行 ----
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/lumibox /usr/local/bin/lumibox
COPY --from=build --chown=65532:65532 --chmod=700 /out/data /data
COPY --from=build --chmod=1777 /out/tmp /tmp
USER 65532:65532
ENV LUMIBOX_LISTEN=0.0.0.0:8650 \
    LUMIBOX_DATA=/data \
    TMPDIR=/tmp
VOLUME ["/data"]
EXPOSE 8650
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["/usr/local/bin/lumibox", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/lumibox"]
CMD ["serve"]
