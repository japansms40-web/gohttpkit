# shellcheck shell=bash
# gohttpkit 的「改动路径 → 检查」规则，由 execkit stacktest 的 suggest-checks.sh 读取；写法见那个脚本的文件头。
# 先在 scripts/test-suggest-checks.sh 加用例，看它失败再改这里。

# agentguard 是独立子模块，它的包不能在仓库根编译，由下面的 tools 规则单独测
pkgs=$(tr ' ' '\n' <<<"$pkgs" | sed '/^\.\/tools\/agentguard/d' | paste -sd ' ')

# 增量 lint 的起点：工作树的改动是 HEAD，按 git 范围列时是分叉点，否则已经提交的改动查不到。本文件由公共脚本 source，$1 就是那个范围
since=HEAD
[[ ${1:-} != *...* ]] || since=$(git merge-base "${1%%...*}" "${1##*...}")

rule unit '^(errors|examples|geo|httpx|logger|netproxy|traffic|versionreg)/.*\.go$' go test -count=1 '{pkgs}'
rule char '^httpx/' make char
rule static '\.go$|^\.golangci\.yml$' "make check-errors check-test-layout check-pkg-doc check-style vet lint-new BASE_REV=$since"
rule race '^(httpx|logger|netproxy|traffic|versionreg)/.*\.go$' go test -race -count=1 '{pkgs}'
rule cover '^(errors|geo|httpx|logger|netproxy|traffic|versionreg)/.*\.go$' make cover
rule fuzz '^(httpx|netproxy|versionreg)/.*\.go$|^geo/locale_web' make fuzz
rule examples '^(examples|httpx|logger|netproxy)/.*\.go$' make examples
rule deps '^go\.(mod|sum)$' make tidy-check build test
rule tools '^tools/agentguard/' make tools-check
rule governance '^(Makefile|\.golangci\.yml|\.agentguard\.yml)$|_test\.go$' make governance
rule agents '^(AGENTS|CLAUDE|GEMINI)\.md$|^\.cursor/|^tools/agentguard/shared_rules\.md$' make agents-sync-check check-agents-docs
rule scripts '^scripts/.*\.sh$|^\.githooks/' 'for f in scripts/*.sh .githooks/*; do bash -n "$f" || exit 1; done'
rule skills '^\.agents/skills/' bash .agents/skills/gohttpkit-verify/scripts/test-suggest-checks.sh
# 正则不能写「不以 _test 结尾」，只能逐个字母排除
rule downstream '^(errors|geo|httpx|logger|netproxy|traffic|versionreg)/.*([^t]|[^s]t|[^e]st|[^t]est|[^_]test)\.go$' '对外行为有变化时更新 CHANGELOG.md，并写明哪些下游要跟着升级'
rule docs '\.md$|(^|/)doc\.go$|^\.github/' '通读改动，核对命令与路径真实存在'
