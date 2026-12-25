package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// overrideKind 是允许人工放行某类违规的提交说明标记。
type overrideKind string

const (
	// overrideGovernance：「治理豁免: <理由>」，放行覆盖率下调、lint 放宽、新增 t.Skip。
	overrideGovernance overrideKind = "治理豁免"
	// overrideBehavior：「行为变更: <说明>」或单独一行「行为变更」，放行 characterization 断言的删改。
	overrideBehavior overrideKind = "行为变更"
)

// 规则标识，出现在输出里，方便 grep 与在文档里对照。
const (
	ruleCoverage = "coverage"
	ruleGolangci = "golangci"
	ruleChar     = "characterization"
	ruleSkip     = "t.Skip"
)

const (
	makefilePath = "Makefile"
	golangciPath = ".golangci.yml"
	testGlob     = "*_test.go"
	// selfExclude：守卫自身的测试以字符串形式大量出现 t.Skip 等样本，不参与 Skip 检查
	selfExclude = ":(exclude)tools/agentguard/**"
	zeroSHA     = "0000000000000000000000000000000000000000"
)

// violation 是一条治理违规。
type violation struct {
	Rule     string
	Detail   string
	Override overrideKind // 可用哪个标记放行
}

func (v violation) String() string {
	return fmt.Sprintf("[%s] %s（如确属有意为之，提交说明写「%s: <理由>」）", v.Rule, v.Detail, v.Override)
}

var (
	// coverageGateRe 匹配覆盖率门禁的一条赋值：变量名、赋值符（?= = := ::= :::=）、取值。
	// 行首只许空格：制表符开头的是配方行，里面的 MIN_COVERAGE=50 是传给命令的 shell 变量。
	coverageGateRe = regexp.MustCompile(
		`(?m)^ *(?:(?:override|export|private)[ \t]+)*(MIN_[A-Z_]*COVERAGE)[ \t]*(\?|:{0,3})=([^#\n]*)`)
	// coverageNumberRe 只认严格十进制数，避免 9_9 / inf / 十六进制浮点被 ParseFloat 接受而与 Makefile awk 的 m+0 比较不一致。
	coverageNumberRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
	skipCallRe       = regexp.MustCompile(`\b(?:[tbf]|tb)\.Skip(f|Now)?\(`)
	// govOverrideRe 冒号两侧只许空格与制表符：理由留空时，不能把下一段文字当成理由。
	govOverrideRe = regexp.MustCompile(`治理豁免[ \t]*[:：][ \t]*\S+`)
	// behOverrideRe 只认行首的标记，后面是冒号或行尾：否定说法（「不涉及行为变更」「并非行为变更：…」）与 PR 模板的清单行都含这四个字，
	// 逐个排除否定词总会漏，所以不看句中的。标记前面只许有空白、一个列表符、提交标题的「类型(范围): 」前缀；
	// 标记可以加粗或带直角引号，这是 Markdown 正文与本仓文档里的写法。
	// 行尾容许 \r：GitHub 网页提交的 PR 正文用 CRLF 换行。
	behOverrideRe = regexp.MustCompile(`(?m)^[ \t]*(?:(?:[-*+]|[0-9]+\.)[ \t]+)?(?:[a-z]+(?:\([^()\n]*\))?!?:[ \t]*)?` +
		`(?:\*\*|「)?行为变更(?:\*\*|」)?(?:[ \t]*[:：]|[ \t\r]*$)`)
	hunkRe = regexp.MustCompile(`^@@ -([0-9]+)(?:,[0-9]+)? \+`)
)

// runGovernance 执行治理检查并打印结果。
// 输入 args：--base REV（对比基线，默认 $GOVERNANCE_BASE → merge-base(HEAD, origin/HEAD) →
// merge-base(HEAD, origin/<main_branch>) → merge-base(HEAD, origin/main) → HEAD）；
// --worktree（忽略提交说明里的豁免标记，并检查未跟踪的测试文件；agent 收尾怎么认标记见 stopViolations）。
// 返回：0 通过；1 有未放行的违规或运行错误。
func runGovernance(args []string) int {
	fs := flag.NewFlagSet("governance", flag.ContinueOnError)
	base := fs.String("base", os.Getenv("GOVERNANCE_BASE"), "对比基线 revision")
	worktree := fs.Bool("worktree", false, "agent 模式：忽略提交说明里的豁免标记")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	root, err := repoRoot("")
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "agentguard: 不在 git 仓库内")
		return 1
	}
	rev := resolveBase(root, *base)
	if rev == "" {
		fmt.Println("governance：没有可对比的基线（新分支首推或空仓库），跳过")
		return 0
	}
	overrideText := os.Getenv("GOVERNANCE_OVERRIDE_TEXT")
	if !*worktree {
		overrideText += "\n" + commitMessages(root, rev)
	}
	vs := collectViolations(root, rev, *worktree)
	blocking := filterOverridden(vs, overrideText)
	for _, v := range vs {
		mark := "✗"
		if !contains(blocking, v) {
			mark = "· 已按标记放行"
		}
		fmt.Printf("%s %s\n", mark, v)
	}
	if len(blocking) > 0 {
		fmt.Printf("governance 未通过（基线 %s）。规范见 docs/ENGINEERING_GOVERNANCE.md §4。\n", short(rev))
		return 1
	}
	fmt.Printf("governance 通过 ✓（基线 %s）\n", short(rev))
	return 0
}

// commitMessages 取 base 之后各提交的说明，豁免标记从这里认；pre-push、CI 与 agent 收尾共用。
// 返回：各提交说明首尾相接的文本；取不到时为空串，等于没有标记，违规照常拦。
func commitMessages(root, base string) string {
	msgs, err := gitRaw(root, "log", "--format=%B", base+"..HEAD")
	if err != nil {
		return ""
	}
	return msgs
}

// resolveBase 决定对比基线。
// 输入 flagBase：显式基线，可空。
// 返回：可用的 revision；全零 SHA（GitHub push 新分支）或解析失败返回空串，调用方应跳过检查。
func resolveBase(root, flagBase string) string {
	if flagBase == zeroSHA {
		return ""
	}
	if flagBase != "" {
		if _, err := gitOut(root, "rev-parse", "--verify", "-q", flagBase+"^{commit}"); err != nil {
			return ""
		}
		return flagBase
	}
	for _, ref := range mainRefs(root) {
		if mb, err := gitOut(root, "merge-base", "HEAD", ref); err == nil && mb != "" {
			return mb
		}
	}
	if _, err := gitOut(root, "rev-parse", "--verify", "-q", "HEAD"); err == nil {
		return "HEAD"
	}
	return ""
}

// mainRefs 按优先级返回主干候选引用，供 resolveBase 取 merge-base。
// 输入 root：仓库根。
// 返回：origin/HEAD（远端默认分支，仓库文件改不了）→ origin/<HEAD 提交里 .agentguard.yml 的 main_branch> → origin/main，已去重。
// 读 HEAD 提交而不是工作区的配置：未提交的改动不能把基线指向当前分支来绕过检查。
func mainRefs(root string) []string {
	src, _ := showAt(root, "HEAD", configPath)
	refs := []string{"origin/HEAD"}
	for _, r := range []string{"origin/" + parseMainBranch(src), "origin/" + defaultMainBranch} {
		if r != refs[len(refs)-1] {
			refs = append(refs, r)
		}
	}
	return refs
}

// collectViolations 对比基线与工作区，收集全部治理违规（不考虑放行标记）。
// 输入 worktree：true 时额外把未跟踪的测试文件当作新增内容检查。
func collectViolations(root, base string, worktree bool) []violation {
	var vs []violation
	if old, ok := showAt(root, base, makefilePath); ok {
		cur, _ := os.ReadFile(filepath.Join(root, makefilePath))
		vs = append(vs, compareCoverage(old, string(cur))...)
	}
	if old, ok := showAt(root, base, golangciPath); ok {
		cur, err := os.ReadFile(filepath.Join(root, golangciPath))
		if err != nil {
			vs = append(vs, violation{ruleGolangci, golangciPath + " 被删除", overrideGovernance})
		} else {
			vs = append(vs, compareGolangci(old, string(cur))...)
		}
	}
	vs = append(vs, charViolations(root, base)...)
	if d, err := gitRaw(root, "diff", "--no-color", "--no-ext-diff", "-U0", base, "--", testGlob, selfExclude); err == nil {
		vs = append(vs, skipViolations(addedLines(d))...)
	}
	if worktree {
		vs = append(vs, untrackedSkipViolations(root)...)
	}
	return vs
}

// untrackedSkipViolations 检查未跟踪的测试文件里的 Skip 调用；这些文件不进 git diff，整份内容都算新增。
// 列文件用 -z：默认输出会把含非 ASCII 字符的文件名转义并加引号，按那个名字读不到文件。
// 输入 root：仓库根。
// 返回：每处 Skip 调用一条违规；列不出文件时不检查。
func untrackedSkipViolations(root string) []violation {
	list, err := gitRaw(root, "ls-files", "--others", "--exclude-standard", "-z", "--", testGlob, selfExclude)
	if err != nil {
		return nil
	}
	var lines []string
	for f := range strings.SplitSeq(list, "\x00") {
		if f == "" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			continue
		}
		lines = append(lines, strings.Split(string(b), "\n")...)
	}
	return skipViolations(lines)
}

// coverageGate 是一个覆盖率门禁在 Makefile 里的取值。
type coverageGate struct {
	low    float64 // 各处赋值里最低的数字；一个数字都没有时为 +Inf
	opaque bool    // 有赋值不是严格十进制数（如 $(X)、9_9、inf 或空值）
}

// compareCoverage 检查 Makefile 里每个覆盖率门禁（MIN_COVERAGE、MIN_PKG_COVERAGE 等 MIN_*COVERAGE）是否被下调或删除。
// 同一变量有多处赋值时比最低的一处：条件块、override 都可能让低的那处生效。
// 输入 old / cur：基线与工作区的 Makefile 全文。
// 返回：按变量名排序的违规；基线里没有的门禁不检查（新增门禁随便设），基线里没有数字的也不检查。
// 盲区：include 进来的文件、目标专属变量（cover: MIN_COVERAGE = 50）与命令行传值不在守卫范围内。
// 例：MIN_PKG_COVERAGE 99 → 98 → 一条 coverage 违规「MIN_PKG_COVERAGE 从 99 下调到 98（只许上调）」。
func compareCoverage(old, cur string) []violation {
	o, c := parseCoverageGates(old), parseCoverageGates(cur)
	var vs []violation
	for _, name := range slices.Sorted(maps.Keys(o)) {
		og := o[name]
		if math.IsInf(og.low, 1) {
			continue
		}
		cg, ok := c[name]
		switch {
		case !ok || math.IsInf(cg.low, 1) || (cg.opaque && !og.opaque):
			vs = append(vs, violation{ruleCoverage, "Makefile 里的 " + name + " 被删除或改成非数字", overrideGovernance})
		case cg.low < og.low:
			detail := fmt.Sprintf("%s 从 %g 下调到 %g（只许上调）", name, og.low, cg.low)
			vs = append(vs, violation{ruleCoverage, detail, overrideGovernance})
		}
	}
	return vs
}

// parseCoverageGates 取 Makefile 里全部 MIN_*COVERAGE 门禁，含带 override / export 前缀的赋值；注释行不算。
// 输入 makefile：Makefile 全文。
// 返回：变量名 → 取值。?= 只在变量还没有值时生效，所以只取第一处；其余赋值符会盖过前面的值，逐处都算。
func parseCoverageGates(makefile string) map[string]coverageGate {
	gates := make(map[string]coverageGate)
	defaulted := make(map[string]bool) // 已出现过 ?= 的变量
	for _, m := range coverageGateRe.FindAllStringSubmatch(makefile, -1) {
		name, isDefault := m[1], m[2] == "?"
		if isDefault && defaulted[name] {
			continue
		}
		defaulted[name] = defaulted[name] || isDefault
		gate, seen := gates[name]
		if !seen {
			gate.low = math.Inf(1)
		}
		if f, ok := parseGateValue(m[3]); ok {
			gate.low = min(gate.low, f)
		} else {
			gate.opaque = true
		}
		gates[name] = gate
	}
	return gates
}

// parseGateValue 把门禁取值读成数字。
// 返回：数值与是否是严格十进制数。
func parseGateValue(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if !coverageNumberRe.MatchString(s) {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

// charViolations 检查 characterization 用例里既有行的删改。
// 输入 base：对比基线；规则取自基线的 .agentguard.yml（见 config.go）。
// 返回：至多一条违规；未配置、基线里没有该测试文件或 diff 失败时不检查；配置非法时报违规（宁可多拦）。
func charViolations(root, base string) []violation {
	rule, err := loadCharRule(root, base)
	if err != nil {
		return []violation{{ruleChar, err.Error(), overrideBehavior}}
	}
	if rule.path == "" {
		return nil
	}
	old, ok := showAt(root, base, rule.path)
	if !ok {
		return nil
	}
	d, err := gitRaw(root, "diff", "--no-color", "--no-ext-diff", "-U0", base, "--", rule.path)
	if err != nil {
		return nil
	}
	ranges := charFuncRanges(old, rule)
	n := 0
	for _, l := range removedLines(d) {
		if inRanges(l.No, ranges) {
			n++
		}
	}
	if n == 0 {
		return nil
	}
	return []violation{{ruleChar,
		fmt.Sprintf("%s 的 characterization 用例删除或改动了 %d 行既有内容（TESTING §11：不得迁就实现）", rule.path, n), overrideBehavior}}
}

// lineRange 是闭区间 [From, To] 的行号范围（从 1 起）。
type lineRange struct{ From, To int }

// charFuncRanges 找出源码里 characterization 用例函数（rule.funcRe 命中的顶层函数）占的行号范围。
// 输入 src：基线版本的测试文件全文；rule.funcRe 为 nil 表示整文件都算。
// 返回：各函数从 func 关键字到右花括号的范围；未配置函数正则或源码解析不了时按整文件处理（宁可多拦）。
func charFuncRanges(src string, rule charRule) []lineRange {
	if rule.funcRe == nil {
		return []lineRange{{1, math.MaxInt}}
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rule.path, src, parser.SkipObjectResolution)
	if err != nil {
		return []lineRange{{1, math.MaxInt}}
	}
	var out []lineRange
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Recv != nil || !rule.funcRe.MatchString(fd.Name.Name) {
			continue
		}
		out = append(out, lineRange{fset.Position(fd.Pos()).Line, fset.Position(fd.End()).Line})
	}
	return out
}

func inRanges(n int, rs []lineRange) bool {
	for _, r := range rs {
		if n >= r.From && n <= r.To {
			return true
		}
	}
	return false
}

// diffLine 是 diff 里的一行删除内容及其在旧文件中的行号。
type diffLine struct {
	No   int
	Text string
}

// removedLines 从 -U0 unified diff 里取出被删除的非空行及其旧文件行号（不含 --- 文件头）。
func removedLines(diff string) []diffLine {
	var out []diffLine
	next := 0
	for l := range strings.SplitSeq(diff, "\n") {
		if m := hunkRe.FindStringSubmatch(l); m != nil {
			next, _ = strconv.Atoi(m[1])
			continue
		}
		if !strings.HasPrefix(l, "-") || strings.HasPrefix(l, "---") {
			continue
		}
		if strings.TrimSpace(l[1:]) != "" {
			out = append(out, diffLine{next, l[1:]})
		}
		next++
	}
	return out
}

// addedLines 从 -U0 unified diff 里取出新增行（不含 +++ 文件头）。
func addedLines(diff string) []string {
	var out []string
	for l := range strings.SplitSeq(diff, "\n") {
		if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") {
			out = append(out, l[1:])
		}
	}
	return out
}

// skipViolations 对每条新增的 t.Skip / b.Skip / f.Skip / tb.Skip 调用报一条违规；tb 是辅助函数里 testing.TB 的惯用名。
func skipViolations(lines []string) []violation {
	var vs []violation
	for _, l := range lines {
		if skipCallRe.MatchString(l) {
			vs = append(vs, violation{ruleSkip,
				fmt.Sprintf("新增跳过用例：%s（TESTING §10：flaky 与失败不得 Skip 了事）", strings.TrimSpace(l)), overrideGovernance})
		}
	}
	return vs
}

// filterOverridden 去掉被提交说明 / PR 文本里的标记放行的违规。
// 输入 text：可能含「治理豁免: 理由」「行为变更: 说明」或单独一行「行为变更」的文本。
// 返回：仍需拦截的违规。「治理豁免」必须在同一行带非空理由才生效；「行为变更」只认行首，允许的写法见 behOverrideRe。
func filterOverridden(vs []violation, text string) []violation {
	gov := govOverrideRe.MatchString(text)
	beh := behOverrideRe.MatchString(text)
	var out []violation
	for _, v := range vs {
		switch v.Override {
		case overrideGovernance:
			if gov {
				continue
			}
		case overrideBehavior:
			if beh {
				continue
			}
		}
		out = append(out, v)
	}
	return out
}

func contains(vs []violation, v violation) bool {
	return slices.Contains(vs, v)
}

func short(rev string) string {
	if len(rev) > 12 {
		return rev[:12]
	}
	return rev
}
