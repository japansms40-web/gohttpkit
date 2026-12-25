package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestCompareCoverage(t *testing.T) {
	mk := func(v string) string { return "X ?= 1\nMIN_COVERAGE ?= " + v + "\n" }
	cases := []struct {
		name, old, cur string
		want           int
	}{
		{"下调", mk("98"), mk("97.5"), 1},
		{"不变", mk("98"), mk("98"), 0},
		{"上调", mk("98"), mk("99"), 0},
		{"删除", mk("98"), "X ?= 1\n", 1},
		{"改成变量", mk("98"), "MIN_COVERAGE ?= $(X)\n", 1},
		{"基线没有不检查", "X ?= 1\n", mk("10"), 0},
	}
	for _, c := range cases {
		got := compareCoverage(c.old, c.cur)
		t.Logf("%s → %v", c.name, got)
		if len(got) != c.want {
			t.Fatalf("%s：期望 %d 条违规，得到 %v", c.name, c.want, got)
		}
		if c.want > 0 && (got[0].Rule != ruleCoverage || got[0].Override != overrideGovernance) {
			t.Fatalf("%s：违规标识错误 %+v", c.name, got[0])
		}
	}
}

func TestCompareCoverage_逐包门禁同样只许上调(t *testing.T) {
	base := "MIN_COVERAGE ?= 99\nMIN_PKG_COVERAGE ?= 99\n"
	cases := []struct {
		name, cur string
		want      []string
	}{
		{"逐包下调", "MIN_COVERAGE ?= 99\nMIN_PKG_COVERAGE ?= 98\n", []string{"MIN_PKG_COVERAGE 从 99 下调到 98"}},
		{"逐包删除", "MIN_COVERAGE ?= 99\n", []string{"Makefile 里的 MIN_PKG_COVERAGE 被删除或改成非数字"}},
		{"两个都下调按名字排序", "MIN_COVERAGE ?= 90\nMIN_PKG_COVERAGE ?= 90\n", []string{"MIN_COVERAGE 从 99", "MIN_PKG_COVERAGE 从 99"}},
		{"逐包上调", "MIN_COVERAGE ?= 99\nMIN_PKG_COVERAGE ?= 99.5\n", nil},
	}
	for _, c := range cases {
		got := compareCoverage(base, c.cur)
		t.Logf("%s → %v", c.name, got)
		if len(got) != len(c.want) {
			t.Fatalf("%s：期望 %d 条违规，得到 %v", c.name, len(c.want), got)
		}
		for i, w := range c.want {
			if got[i].Rule != ruleCoverage || got[i].Override != overrideGovernance || !strings.Contains(got[i].Detail, w) {
				t.Fatalf("%s：第 %d 条应含 %q，得到 %+v", c.name, i, w, got[i])
			}
		}
	}
}

func TestCompareCoverage_首次定义生效且只认十进制数(t *testing.T) {
	cases := []struct {
		name, old, cur string
		want           []string
	}{
		{"同名重复取第一处", "MIN_COVERAGE ?= 99\n", "MIN_COVERAGE ?= 50\nMIN_COVERAGE ?= 99\n", []string{"从 99 下调到 50"}},
		{"下划线数字", "MIN_COVERAGE ?= 99\n", "MIN_COVERAGE ?= 9_9\n", []string{"被删除或改成非数字"}},
		{"inf", "MIN_COVERAGE ?= 99\n", "MIN_COVERAGE ?= inf\n", []string{"被删除或改成非数字"}},
		{"十六进制浮点", "MIN_COVERAGE ?= 99\n", "MIN_COVERAGE ?= 0x1.8cp6\n", []string{"被删除或改成非数字"}},
		{"行尾注释", "MIN_COVERAGE ?= 99\n", "MIN_COVERAGE ?= 98 # 注释\n", []string{"从 99 下调到 98"}},
		{"CRLF行尾", "MIN_COVERAGE ?= 99\r\n", "MIN_COVERAGE ?= 98\r\n", []string{"从 99 下调到 98"}},
		{"行尾注释未下调", "MIN_COVERAGE ?= 99\n", "MIN_COVERAGE ?= 99 # 注释\n", nil},
		{"值为空不跨行", "MIN_COVERAGE ?= 99\n", "MIN_COVERAGE ?=\nall:\n", []string{"被删除或改成非数字"}},
		{"基线非数字不检查", "MIN_PKG_COVERAGE ?= $(X)\n", "MIN_PKG_COVERAGE ?= 1\n", nil},
		{"基线没有的新增门禁不检查", "MIN_COVERAGE ?= 99\n", "MIN_COVERAGE ?= 99\nMIN_PKG_COVERAGE ?= 10\n", nil},
	}
	for _, c := range cases {
		got := compareCoverage(c.old, c.cur)
		t.Logf("%s → %v", c.name, got)
		if len(got) != len(c.want) {
			t.Fatalf("%s：期望 %d 条违规，得到 %v", c.name, len(c.want), got)
		}
		for i, w := range c.want {
			if !strings.Contains(got[i].Detail, w) {
				t.Fatalf("%s：第 %d 条应含 %q，得到 %+v", c.name, i, w, got[i])
			}
		}
	}
}

// TestCompareCoverage_其它赋值写法 同一变量的无条件赋值会盖过 ?= 的默认值，漏看就等于门禁可以随手改低。
func TestCompareCoverage_其它赋值写法(t *testing.T) {
	const base = "MIN_COVERAGE ?= 98\n"
	cases := []struct {
		name, old, cur string
		want           []string
	}{
		{"后面加 := 调低", base, base + "MIN_COVERAGE := 50\n", []string{"从 98 下调到 50"}},
		{"后面加 = 调低", base, base + "MIN_COVERAGE = 50\n", []string{"从 98 下调到 50"}},
		{"后面加 ::= 调低", base, base + "MIN_COVERAGE ::= 50\n", []string{"从 98 下调到 50"}},
		{"后面加 override 调低", base, base + "override MIN_COVERAGE = 50\n", []string{"从 98 下调到 50"}},
		{"后面加 export 调低", base, base + "export MIN_COVERAGE=50\n", []string{"从 98 下调到 50"}},
		{"override 与 export 叠加", base, base + "override export MIN_COVERAGE := 50\n", []string{"从 98 下调到 50"}},
		{"条件块里缩进调低", base, base + "ifdef FAST\n  MIN_COVERAGE := 50\nendif\n", []string{"从 98 下调到 50"}},
		{"前面加 := 调低", base, "MIN_COVERAGE := 50\n" + base, []string{"从 98 下调到 50"}},
		{"多处赋值取最低", base, "MIN_COVERAGE := 60\nMIN_COVERAGE := 50\nMIN_COVERAGE := 99\n", []string{"从 98 下调到 50"}},
		{"后面加赋值改成变量", base, base + "MIN_COVERAGE := $(X)\n", []string{"被删除或改成非数字"}},
		{"后面加赋值清空", base, base + "MIN_COVERAGE :=\n", []string{"被删除或改成非数字"}},
		{"基线用 := 时调低", "MIN_COVERAGE := 98\n", "MIN_COVERAGE := 90\n", []string{"从 98 下调到 90"}},
		{"基线用 := 时删除", "MIN_COVERAGE := 98\n", "all:\n", []string{"被删除或改成非数字"}},

		{"?= 换成 := 同值", base, "MIN_COVERAGE := 98\n", nil},
		{"后面加 := 调高", base, base + "MIN_COVERAGE := 99\n", nil},
		{"注释行不算", base, base + "# MIN_COVERAGE := 50\n#MIN_COVERAGE = 50\n", nil},
		{"配方行里的 shell 变量不算", base, base + "all:\n\tMIN_COVERAGE=50 ./x.sh\n", nil},
		{"只导出不赋值不算", base, base + "export MIN_COVERAGE\n", nil},
		{"后出现的 ?= 不生效", base, base + "MIN_COVERAGE ?= 50\n", nil},
		{"基线本来就有更低的赋值", base + "MIN_COVERAGE := 50\n", base + "MIN_COVERAGE := 50\n", nil},
		{"基线本来就有非数字的赋值", base + "export MIN_COVERAGE := $(X)\n", base + "export MIN_COVERAGE := $(X)\n", nil},
		{
			"基线有非数字的赋值时默认值下调", base + "export MIN_COVERAGE := $(X)\n",
			"MIN_COVERAGE ?= 90\nexport MIN_COVERAGE := $(X)\n", []string{"从 98 下调到 90"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := compareCoverage(c.old, c.cur)
			t.Logf("%v", got)
			if len(got) != len(c.want) {
				t.Fatalf("期望 %d 条违规，得到 %v", len(c.want), got)
			}
			for i, w := range c.want {
				if got[i].Rule != ruleCoverage || !strings.Contains(got[i].Detail, w) {
					t.Errorf("第 %d 条应含 %q，得到 %+v", i, w, got[i])
				}
			}
		})
	}
}

func TestDiffLines(t *testing.T) {
	diff := "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1,2 +1,2 @@\n-\told()\n-   \n+\tnew()\n+\tt.Skip(\"x\")\n"
	if got := removedLines(diff); len(got) != 1 || got[0] != (diffLine{1, "\told()"}) {
		t.Fatalf("removedLines 应只取非空删除行且跳过 --- 头，得到 %v", got)
	}
	// 多个 hunk：行号按各自 hunk 头的旧文件起点累加；空白删除行也占行号
	multi := "@@ -3,2 +3,0 @@\n-a\n-\n@@ -10 +8 @@\n-b\n+c\n@@ -20,0 +18,1 @@\n+d\n"
	got := removedLines(multi)
	t.Logf("%v", got)
	if len(got) != 2 || got[0] != (diffLine{3, "a"}) || got[1] != (diffLine{10, "b"}) {
		t.Fatalf("多 hunk 行号错误，得到 %v", got)
	}
	if got := addedLines(diff); len(got) != 2 || got[1] != "\tt.Skip(\"x\")" {
		t.Fatalf("addedLines 应跳过 +++ 头，得到 %q", got)
	}
}

func TestCharFuncRanges(t *testing.T) {
	src := "package internal\n\n" + // 1-2
		"func TestDoRequest_A(t *testing.T) {\n\tassert(1)\n}\n\n" + // 3-5
		"func TestReqA_B(t *testing.T) {\n\tassert(2)\n}\n\n" + // 7-9
		"func (r *rec) TestDoRequest_方法不算() {}\n\n" + // 11
		"func TestDoRawRequest_C(t *testing.T) { assert(3) }\n" // 13
	got := charFuncRanges(src, testCharRule)
	t.Logf("%v", got)
	want := []lineRange{{3, 5}, {13, 13}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("期望 %v，得到 %v", want, got)
	}
	if !inRanges(4, got) || inRanges(8, got) || inRanges(6, got) {
		t.Fatalf("inRanges 判定错误：%v", got)
	}
	if got := charFuncRanges("package x\nfunc {", testCharRule); len(got) != 1 || got[0].From != 1 || !inRanges(1<<30, got) {
		t.Fatalf("解析失败应按整文件处理，得到 %v", got)
	}
	if got := charFuncRanges(src, charRule{path: testCharPath}); len(got) != 1 || !inRanges(8, got) {
		t.Fatalf("未配置函数正则应按整文件处理，得到 %v", got)
	}
}

func TestSkipViolations(t *testing.T) {
	lines := []string{`t.Skip("flaky")`, `b.Skipf("x %d", 1)`, `f.SkipNow()`, `// 这里不 t.Skipped()`, `ts.Skip(1)`, `skip := true`}
	vs := skipViolations(lines)
	t.Logf("%v", vs)
	if len(vs) != 3 {
		t.Fatalf("期望 t/b/f 三种 Skip 调用各报一条，得到 %d：%v", len(vs), vs)
	}
}

func TestSkipViolations_辅助函数里的tb(t *testing.T) {
	cases := []struct {
		name, line string
		want       int
	}{
		{"tb.Skip 报违规", `	tb.Skip("缺少依赖")`, 1},
		{"tb.Skipf 报违规", `	tb.Skipf("缺少 %s", name)`, 1},
		{"tb.SkipNow 报违规", `	tb.SkipNow()`, 1},
		{"tb.Skipped 只是查询", `	if tb.Skipped() {`, 0},
		{"tb.Helper 正常写法", `	tb.Helper()`, 0},
		{"以 tb 结尾的其它变量", `	mytb.Skip(1)`, 0},
	}
	for _, c := range cases {
		got := skipViolations([]string{c.line})
		t.Logf("%s → %v", c.name, got)
		if len(got) != c.want {
			t.Errorf("%s：期望 %d 条违规，得到 %v", c.name, c.want, got)
		}
	}
}

// TestUntrackedSkipViolations_文件名含非ASCII字符 未跟踪文件不进 git diff，只能靠 ls-files 列出后逐个读内容。
func TestUntrackedSkipViolations_文件名含非ASCII字符(t *testing.T) {
	const skipping = "package pkg\nfunc TestA(t *testing.T) { t.Skip(\"later\") }\n"
	const normal = "package pkg\nfunc TestA(t *testing.T) { t.Log(\"ok\") }\n"
	cases := []struct {
		name  string
		files map[string]string
		want  int
	}{
		{"没有未跟踪文件", nil, 0},
		{"中文文件名含 Skip", map[string]string{"重试_test.go": skipping}, 1},
		{"中文目录名含 Skip", map[string]string{"用例/a_test.go": skipping}, 1},
		{"文件名含空格与中文混排", map[string]string{"a 重试_test.go": skipping, "b_test.go": skipping}, 2},
		{"中文文件名正常用例", map[string]string{"重试_test.go": normal}, 0},
		{"非测试文件不检查", map[string]string{"重试.go": skipping}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			initRepo(t, dir, map[string]string{"a.txt": "1\n"})
			for p, src := range c.files {
				full := filepath.Join(dir, p)
				if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(src), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got := untrackedSkipViolations(dir)
			t.Logf("%v", got)
			if len(got) != c.want {
				t.Fatalf("期望 %d 条违规，得到 %v", c.want, got)
			}
		})
	}
}

func TestFilterOverridden(t *testing.T) {
	vs := []violation{
		{ruleCoverage, "c", overrideGovernance},
		{ruleChar, "h", overrideBehavior},
	}
	cases := []struct {
		name, text string
		want       int
	}{
		{"无标记", "feat: x", 2},
		{"治理豁免带理由", "治理豁免: 删掉死代码后分母变化", 1},
		{"治理豁免全角冒号", "治理豁免：理由", 1},
		{"治理豁免无理由不生效", "治理豁免: ", 2},
		{"行为变更", "行为变更：重试次数 3→5", 1},
		{"两者都有", "行为变更\n治理豁免: x", 0},
	}
	for _, c := range cases {
		if got := filterOverridden(vs, c.text); len(got) != c.want {
			t.Fatalf("%s：期望剩 %d 条，得到 %v", c.name, c.want, got)
		}
	}
}

// prTemplatePath 是仓库 PR 模板相对本包目录的路径；CI 会把按它填写的 PR 正文当作放行文本传入。
const prTemplatePath = "../../.github/pull_request_template.md"

func TestFilterOverridden_行为变更标记的有效写法(t *testing.T) {
	template, err := os.ReadFile(prTemplatePath)
	if err != nil {
		t.Fatal(err)
	}
	// 摘自 .github/pull_request_template.md 的清单行；模板改了措辞，这一写法仍不得放行
	const templateLine = "- [ ] 删除或修改 characterization 断言的，已在摘要标注「行为变更」（`docs/TESTING.md` §11）"
	cases := []struct {
		name, text string
		released   bool
	}{
		{"PR 模板原文不放行", string(template), false},
		{"PR 模板清单行不放行", templateLine, false},
		{"PR 模板清单行勾选后也不放行", strings.Replace(templateLine, "[ ]", "[x]", 1), false},
		{"句中写无行为变更不放行", "只改注释，无行为变更。", false},
		{"行末写无行为变更不放行", "只改注释，无行为变更", false},
		{"无行为变更后接冒号不放行", "无行为变更: 只改注释", false},
		{"未字与不字否定不放行", "未行为变更\n不行为变更：x", false},
		{"行末写没有行为变更不放行", "只改注释，没有行为变更", false},
		{"没有行为变更后接冒号不放行", "没有行为变更：只改注释", false},
		{"正文顺带提到不放行", "这个行为变更标记由人写", false},
		{"半角冒号加说明", "行为变更: 重试次数 3→5", true},
		{"全角冒号加说明", "行为变更：重试次数 3→5", true},
		{"行末写不涉及行为变更不放行", "只重构，不涉及行为变更", false},
		{"行末写未引入行为变更不放行", "本次未引入行为变更", false},
		{"并非行为变更后接冒号不放行", "并非行为变更：只改注释", false},
		{"行首不是标记不放行", "确有行为变更：重试次数 3→5", false},
		{"行首写有行为变更不放行", "有行为变更：重试次数 3→5", false},
		{"行首提到标记但后面不是冒号不放行", "行为变更标记由人写", false},
		{"提交标题里写不涉及行为变更不放行", "refactor(httpx): 不涉及行为变更", false},
		{"提交标题前缀后紧跟标记", "fix(httpx): 行为变更: 重试次数 3→5", true},
		{"提交标题带感叹号且用全角冒号", "feat!: 行为变更：重试次数 3→5", true},
		{"压缩合并时列在星号后的提交标题", "* fix(httpx,geo)!: 行为变更: 重试次数 3→5", true},
		{"编号列表项", "1. 行为变更: 只改构造调用", true},
		{"加粗的标记", "- **行为变更**：重试次数 3→5", true},
		{"连同说明一起加粗", "**行为变更: 重试次数 3→5**", true},
		{"带直角引号的标记", "「行为变更: 重试次数 3→5」", true},
		{"行首有空格", "  行为变更: 重试次数 3→5", true},
		{"列表项里写说明", "- 行为变更: 只改构造调用", true},
		{"冒号前有空格", "行为变更 : 重试次数 3→5", true},
		{"单独一行", "fix(httpx): x\n\n行为变更\n\n测试：make char", true},
		{"单独一行且行尾有空格", "行为变更 \t\n测试：make char", true},
		{"PR 正文用 CRLF 换行时的单独一行", "摘要\r\n行为变更\r\n测试：make char\r\n", true},
		{"模板原文之外另写了说明", string(template) + "\n行为变更: 重试次数 3→5\n", true},
	}
	for _, c := range cases {
		blocking := filterOverridden([]violation{{ruleChar, "h", overrideBehavior}}, c.text)
		if released := len(blocking) == 0; released != c.released {
			t.Errorf("%s：放行=%v，期望 %v", c.name, released, c.released)
		}
	}
}

func TestFilterOverridden_治理豁免理由须与标记同行(t *testing.T) {
	cases := []struct {
		name, text string
		released   bool
	}{
		{"理由为空但后面还有测试行", "治理豁免:\n\n测试：make check", false},
		{"全角冒号后换行", "治理豁免：\n测试：make check", false},
		{"冒号后只有空格与制表符再换行", "治理豁免: \t\n测试：make check", false},
		{"CRLF 换行时理由为空", "治理豁免:\r\n测试：make check\r\n", false},
		{"标记与冒号分在两行", "治理豁免\n: 理由", false},
		{"同行理由", "治理豁免: 删掉死代码后分母变化\n\n测试：make check", true},
		{"冒号两侧有空格与制表符", "治理豁免 \t: \t理由", true},
	}
	for _, c := range cases {
		blocking := filterOverridden([]violation{{ruleCoverage, "c", overrideGovernance}}, c.text)
		if released := len(blocking) == 0; released != c.released {
			t.Errorf("%s：放行=%v，期望 %v", c.name, released, c.released)
		}
	}
}

// TestRunGovernance_真实仓库端到端 在临时 git 仓库里走一遍：基线提交 → 工作区放宽 → 检查失败 → 提交说明豁免 → 通过。
func TestRunGovernance_真实仓库端到端(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(p, s string) {
		t.Helper()
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	git("config", "commit.gpgsign", "false")
	write(makefilePath, "MIN_COVERAGE ?= 98\n")
	write(golangciPath, baseGolangci)
	write(configPath, testConfig)
	write(testCharPath, charSrc("3", "1"))
	git("add", ".")
	git("commit", "-q", "-m", "base")
	t.Chdir(dir)
	t.Setenv("GOVERNANCE_BASE", "")
	t.Setenv("GOVERNANCE_OVERRIDE_TEXT", "")

	if code := runGovernance([]string{"--base", "HEAD"}); code != 0 {
		t.Fatalf("无改动应通过，退出码 %d", code)
	}

	// 只改非 char 用例、在 char 用例里只新增行：都不算删改
	write(testCharPath, charSrc("3", "2")+"\nfunc TestDoRequest_新增(t *testing.T) {}\n")
	if vs := charViolations(dir, "HEAD"); len(vs) != 0 {
		t.Fatalf("非 char 用例改动与新增 char 用例不应报违规，得到 %v", vs)
	}

	// 工作区里改配置（换文件 / 清空）不能绕过：规则取自基线
	write(configPath, "characterization:\n  file: other_test.go\n")
	write(testCharPath, charSrc("4", "1"))
	if vs := charViolations(dir, "HEAD"); len(vs) != 1 {
		t.Fatalf("工作区改配置不应绕过 char 检查，得到 %v", vs)
	}
	write(configPath, testConfig)

	write(makefilePath, "MIN_COVERAGE ?= 90\n")
	write(testCharPath, charSrc("5", "1"))
	write("pkg/new_test.go", "package pkg\nfunc TestB(t *testing.T) { t.Skip(\"later\") }\n")
	vs := collectViolations(dir, "HEAD", true)
	t.Logf("%v", vs)
	for _, rule := range []string{ruleCoverage, ruleChar, ruleSkip} {
		if !anyRule(vs, rule) {
			t.Fatalf("应报 %s 违规，得到 %v", rule, vs)
		}
	}
	if code := runGovernance([]string{"--base", "HEAD", "--worktree"}); code != 1 {
		t.Fatalf("有违规应退出 1，得到 %d", code)
	}

	base := strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))
	git("add", ".")
	git("commit", "-q", "-m", "chore: x\n\n治理豁免: 测试用\n行为变更：断言 3→5")
	if code := runGovernance([]string{"--base", base}); code != 0 {
		t.Fatalf("提交说明带标记应放行，退出码 %d", code)
	}
	if code := runGovernance([]string{"--base", base, "--worktree"}); code != 1 {
		t.Fatalf("--worktree 不认提交说明标记，应退出 1，得到 %d", code)
	}
	if code := runGovernance([]string{"--base", zeroSHA}); code != 0 {
		t.Fatalf("全零基线应跳过，退出码 %d", code)
	}
}

// testCharPath / testConfig / testCharRule 是测试用的 char 规则：文件里只有 TestDoRequest_ / TestDoRawRequest_ 算 char 用例。
const (
	testCharPath = "internal/request_test.go"
	testConfig   = "characterization:\n  file: " + testCharPath + "\n  func_pattern: ^Test(DoRequest|DoRawRequest)_\n"
)

var testCharRule = charRule{path: testCharPath, funcRe: regexp.MustCompile(`^Test(DoRequest|DoRawRequest)_`)}

// TestCharViolations_基线配置 覆盖基线侧配置的三种形态：没有配置不检查、配置非法报违规、只配文件按整文件检查。
func TestCharViolations_基线配置(t *testing.T) {
	cases := []struct {
		name, config string // config 为空表示基线没有 .agentguard.yml
		change       func() string
		wantN        int
	}{
		{name: "没有配置不检查", change: func() string { return charSrc("5", "1") }, wantN: 0},
		{name: "配置非法报违规", config: "characterization: [", change: func() string { return charSrc("3", "1") }, wantN: 1},
		{name: "只配文件时改普通用例也算", config: "characterization:\n  file: " + testCharPath + "\n", change: func() string { return charSrc("3", "2") }, wantN: 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{testCharPath: charSrc("3", "1")}
			if c.config != "" {
				files[configPath] = c.config
			}
			initRepo(t, dir, files)
			if err := os.WriteFile(filepath.Join(dir, testCharPath), []byte(c.change()), 0o600); err != nil {
				t.Fatal(err)
			}
			vs := charViolations(dir, "HEAD")
			t.Logf("%v", vs)
			if len(vs) != c.wantN {
				t.Fatalf("期望 %d 条违规，得到 %v", c.wantN, vs)
			}
		})
	}
}

// charSrc 生成一个含 char 用例（TestDoRequest_A 断言 charVal）与普通用例（TestReqA_B 断言 otherVal）的测试文件。
func charSrc(charVal, otherVal string) string {
	return "package internal\n\nfunc TestDoRequest_A(t *testing.T) {\n\tassert(" + charVal + ")\n}\n\n" +
		"func TestReqA_B(t *testing.T) {\n\tassert(" + otherVal + ")\n}\n"
}

// TestResolveBase_主干分支 基线按 GOVERNANCE_BASE → origin/HEAD → HEAD 提交里声明的 main_branch → origin/main → HEAD 取。
func TestResolveBase_主干分支(t *testing.T) {
	setup := func(t *testing.T, cfg string) (dir, base string) {
		t.Helper()
		dir = t.TempDir()
		files := map[string]string{"a.txt": "1\n"}
		if cfg != "" {
			files[configPath] = cfg
		}
		initRepo(t, dir, files)
		base = mustGit(t, dir, "rev-parse", "HEAD")
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mustGit(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-am", "feature")
		return dir, base
	}

	t.Run("HEAD 提交声明的主干", func(t *testing.T) {
		dir, base := setup(t, "main_branch: insgo190\n")
		mustGit(t, dir, "update-ref", "refs/remotes/origin/insgo190", base)
		if got := resolveBase(dir, ""); got != base {
			t.Fatalf("基线=%q，期望 merge-base(HEAD, origin/insgo190)=%q", got, base)
		}
	})
	t.Run("工作区改 main_branch 不生效", func(t *testing.T) {
		dir, base := setup(t, "main_branch: insgo190\n")
		mustGit(t, dir, "update-ref", "refs/remotes/origin/insgo190", base)
		head := mustGit(t, dir, "rev-parse", "HEAD")
		mustGit(t, dir, "update-ref", "refs/remotes/origin/feature", head)
		if err := os.WriteFile(filepath.Join(dir, configPath), []byte("main_branch: feature\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := resolveBase(dir, ""); got != base {
			t.Fatalf("未提交的配置改动不应改变基线：得到 %q，期望 %q", got, base)
		}
	})
	t.Run("origin/HEAD 优先于配置", func(t *testing.T) {
		dir, base := setup(t, "main_branch: other\n")
		mustGit(t, dir, "update-ref", "refs/remotes/origin/insgo190", base)
		mustGit(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/insgo190")
		if got := resolveBase(dir, ""); got != base {
			t.Fatalf("基线=%q，期望按 origin/HEAD 取 %q", got, base)
		}
	})
	t.Run("未配置回落 origin/main", func(t *testing.T) {
		dir, base := setup(t, "")
		mustGit(t, dir, "update-ref", "refs/remotes/origin/main", base)
		if got := resolveBase(dir, ""); got != base {
			t.Fatalf("基线=%q，期望 %q", got, base)
		}
	})
	t.Run("都取不到回落 HEAD", func(t *testing.T) {
		dir, _ := setup(t, "main_branch: insgo190\n")
		if got := resolveBase(dir, ""); got != "HEAD" {
			t.Fatalf("基线=%q，期望 HEAD", got)
		}
	})
}
