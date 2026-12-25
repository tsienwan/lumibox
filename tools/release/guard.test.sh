#!/usr/bin/env bash
# 只用模拟发布列表，不连接代码托管服务。
set -euo pipefail
gh() {
  [[ "$1" == api && "$2" == --paginate ]] || return 1
  if [[ "$VERSIONS" == offline ]]; then return 1; fi
  printf '%s\n' "$VERSIONS"
}
export -f gh
export GITHUB_REPOSITORY=example/project
export TAG=v1.10.0
for versions in "" $'v1.9.9\nv1.8.0' ; do
  VERSIONS="$versions" bash tools/release/guard.sh
done
for versions in v1.10.0 $'v1.9.9\nv1.10.1' v2.0.0 offline; do
  if VERSIONS="$versions" bash tools/release/guard.sh >/dev/null; then
    echo "不应允许发布：$versions"
    exit 1
  fi
done
echo "首发、升级、重复、回退和查询失败测试通过"
