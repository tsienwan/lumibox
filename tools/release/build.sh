#!/usr/bin/env bash
# CI 和发布共用相同的交叉编译目标。开发检查不写入更新公钥。
set -euo pipefail
mkdir -p dist
flags="-s -w -X main.version=${TAG:-dev} -X main.updateRepo=${GITHUB_REPOSITORY:-} -X main.updateKey=${UPDATE_KEY:-}"
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
  os=${target%/*}
  arch=${target#*/}
  out="dist/lumibox_${os}_${arch}"
  if [[ "$os" == windows ]]; then out="$out.exe"; fi
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "$flags" -o "$out" ./cmd/lumibox
done
