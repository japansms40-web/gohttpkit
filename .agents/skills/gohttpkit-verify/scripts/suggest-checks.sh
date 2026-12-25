#!/usr/bin/env bash
# 按改动文件列出 gohttpkit 该跑的检查，只打印不执行：suggest-checks.sh [git 范围|--stdin]
#
# 匹配规则的脚本取自 execkit 的 stacktest 模块，与各执行端仓库同一份；按固定版本下载到模块缓存，
# 不写进 go.mod：execkit 依赖本仓库，反过来依赖会成环。
set -Eeuo pipefail

readonly ENGINE=github.com/japansms40-web/execkit/stacktest@v0.1.0

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)
# 私有模块：直接从 git 取，不经公共代理，也不向公共校验库查询它的路径
export PATH=$PATH:/usr/local/go/bin GOPRIVATE=github.com/japansms40-web/*
cd "$root"
info=$(go mod download -json "$ENGINE" 2>&1) || { printf '%s\n取不到 %s，按 checks.sh 自己挑检查\n' "$info" "$ENGINE" >&2; exit 1; }
dir=$(sed -n 's/^[[:space:]]*"Dir": "\(.*\)",*$/\1/p' <<<"$info")
exec bash "$dir/scripts/suggest-checks.sh" "$root/.agents/skills/gohttpkit-verify/checks.sh" "$@"
