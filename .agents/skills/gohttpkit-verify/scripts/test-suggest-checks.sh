#!/usr/bin/env bash
# checks.sh 的离线用例：每类改动命中哪些检查。不编译、不跑测试
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$here/../../../.." || exit 1
failed=0
total=0

# 每行：改动路径|期望命中的检查（按输出顺序，空格分隔）
while IFS='|' read -r path want; do
    total=$((total + 1))
    got=$(bash "$here/suggest-checks.sh" --stdin <<<"$path" | sed -n 's/^\[\([a-z-]*\)\].*/\1/p' | grep -v '^diff-check$' | paste -sd ' ')
    if [[ $got == "$want" ]]; then
        printf '  ✓ %s\n' "$path"
    else
        failed=$((failed + 1))
        printf '  ✗ %s：期望 [%s]，实际 [%s]\n' "$path" "$want" "$got"
    fi
done <<'CASES'
httpx/client.go|unit char static race cover fuzz examples downstream
httpx/interceptor/bridge.go|unit char static race cover fuzz examples downstream
httpx/interceptor/bridge_test.go|unit char static race cover fuzz examples governance
httpx/interceptor/html_text.go|unit char static race cover fuzz examples downstream
httpx/characterization_test.go|unit char static race cover fuzz examples governance
netproxy/socks5_dialer.go|unit static race cover fuzz examples downstream
netproxy/proxy_test.go|unit static race cover fuzz examples governance
logger/config.go|unit static race cover examples downstream
geo/locale_web.go|unit static cover fuzz downstream
geo/timezone.go|unit static cover downstream
errors/retry.go|unit static cover downstream
examples/quickstart/main.go|unit static examples
tools/agentguard/shell.go|static tools
tools/agentguard/shared_rules.md|tools agents docs
go.mod|deps
Makefile|governance
.golangci.yml|static governance
.agentguard.yml|governance
AGENTS.md|agents docs
.githooks/pre-push|scripts
scripts/agent-guard.sh|scripts
.agents/skills/gohttpkit-verify/checks.sh|skills
.github/workflows/ci.yml|docs
CHANGELOG.md|docs
.gitignore|unmatched
CASES
printf '  共 %d 条，失败 %d 条\n' "$total" "$failed"
((failed == 0))
