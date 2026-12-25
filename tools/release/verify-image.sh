#!/usr/bin/env bash
# 发布时先验签，再核对目标程序、平台和版本，防止误用其他有效签名的附件。
set -euo pipefail
file=$1
arch=$2
info=$(go version -m "$file")
grep -Eq '^[[:space:]]*path[[:space:]]+github\.com/tsienwan/lumibox/cmd/lumibox$' <<< "$info"
grep -Eq '^[[:space:]]*build[[:space:]]+GOOS=linux$' <<< "$info"
grep -Eq "^[[:space:]]*build[[:space:]]+GOARCH=$arch$" <<< "$info"
chmod u+x "$file"
version=$("$file" version)
[[ "$version" == "$TAG" ]] || { echo "::error::程序版本与标签不一致"; exit 1; }
