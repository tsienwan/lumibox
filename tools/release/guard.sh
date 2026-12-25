#!/usr/bin/env bash
# 镜像与发布分属不同任务，重跑失败任务时也要重新防止版本回退。
set -euo pipefail
[[ "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 1
versions=$(gh api --paginate "repos/$GITHUB_REPOSITORY/releases?per_page=100" --jq ".[] | select((.draft == false and .prerelease == false) or .tag_name == \"$TAG\") | .tag_name")
newest=$(printf '%s\n' "$versions" "$TAG" | grep -Ex 'v[0-9]+\.[0-9]+\.[0-9]+' | sort -V | tail -1)
if [[ "$newest" != "$TAG" ]] || grep -Fxq "$TAG" <<< "$versions"; then
  echo "::error::版本必须比正式版新，且同名发布或草稿不能已存在"
  exit 1
fi
