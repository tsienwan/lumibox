#!/usr/bin/env bash
# 在 Linux 的编译任务中使用刚构建的开发版本，反例也用真实的二进制。
set -euo pipefail
file=dist/lumibox_linux_amd64
check=tools/release/verify-image.sh
TAG=dev bash "$check" "$file" amd64
if TAG=v9.9.9 bash "$check" "$file" amd64 >/dev/null; then
  echo "未拦截错误版本"
  exit 1
fi
if TAG=dev bash "$check" "$file" arm64; then
  echo "未拦截错误架构"
  exit 1
fi
echo "程序、版本与架构检查通过"
