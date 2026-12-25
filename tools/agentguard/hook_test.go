package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// callHook 以 stdin 调 runHook，捕获退出码、stdout、stderr。改了进程级 os.Std*，测试不得并行。
func callHook(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	errR, errW, _ := os.Pipe()
	oldIn, oldOut, oldErr := os.Stdin, os.Stdout, os.Stderr
	os.Stdin, os.Stdout, os.Stderr = inR, outW, errW
	defer func() { os.Stdin, os.Stdout, os.Stderr = oldIn, oldOut, oldErr }()
	go func() { _, _ = io.WriteString(inW, stdin); _ = inW.Close() }()
	code := runHook(args)
	_ = outW.Close()
	_ = errW.Close()
	out, _ := io.ReadAll(outR)
	errOut, _ := io.ReadAll(errR)
	t.Logf("hook %v → code=%d stdout=%s stderr=%s", args, code, out, errOut)
	return code, string(out), string(errOut)
}

func input(t *testing.T, m map[string]any) string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHook_Claude前置裁决(t *testing.T) {
	root := newRepo(t, "feat/x")
	bash := func(cmd string) string {
		return input(t, map[string]any{"cwd": root, "tool_name": "Bash", "tool_input": map[string]any{"command": cmd}})
	}
	code, out, _ := callHook(t, bash("git push --force"), "--agent", "claude", "--event", "pre-tool")
	if code != 0 || !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, `"hookEventName":"PreToolUse"`) {
		t.Fatalf("强推应输出 deny JSON，得到 code=%d out=%s", code, out)
	}
	if code, out, _ = callHook(t, bash("go test ./..."), "--agent", "claude", "--event", "pre-tool"); code != 0 || out != "" {
		t.Fatalf("放行时应无输出，得到 code=%d out=%s", code, out)
	}

	// 门禁基础设施不弹确认框：前置放行，放宽由治理守卫在改后 / 收尾识别
	edit := input(t, map[string]any{"cwd": root, "tool_name": "Edit", "tool_input": map[string]any{"file_path": filepath.Join(root, ".golangci.yml")}})
	if _, out, _ = callHook(t, edit, "--agent", "claude", "--event", "pre-tool"); out != "" {
		t.Fatalf("改门禁配置应直接放行、不弹确认，得到 %s", out)
	}
	gitInternal := input(t, map[string]any{"cwd": root, "tool_name": "Write", "tool_input": map[string]any{"file_path": filepath.Join(root, ".git", "config")}})
	if _, out, _ = callHook(t, gitInternal, "--agent", "claude", "--event", "pre-tool"); !strings.Contains(out, `"deny"`) {
		t.Fatalf("改 .git 内部应拒绝，得到 %s", out)
	}
	if strings.Contains(out, `"ask"`) {
		t.Fatalf("任何情况都不应输出 ask，得到 %s", out)
	}

	read := input(t, map[string]any{"cwd": root, "tool_name": "Read", "tool_input": map[string]any{"file_path": filepath.Join(root, ".env")}})
	if _, out, _ = callHook(t, read, "--agent", "claude", "--event", "pre-tool"); !strings.Contains(out, `"deny"`) {
		t.Fatalf("读 .env 应拒绝，得到 %s", out)
	}
}

func TestHook_Codex前置裁决用退出码2(t *testing.T) {
	root := newRepo(t, "feat/x")
	in := input(t, map[string]any{"cwd": root, "tool_name": "Bash", "tool_input": map[string]any{"command": []any{"bash", "-lc", "git tag -d v1"}}})
	code, _, errOut := callHook(t, in, "--agent", string(agentCodex), "--event", "pre-tool")
	if code != 2 || !strings.Contains(errOut, "tag") {
		t.Fatalf("Codex 拦截应退出 2 并写 stderr，得到 %d %q", code, errOut)
	}
	patch := "*** Begin Patch\n*** Update File: .github/workflows/ci.yml\n@@\n-a\n+b\n*** End Patch"
	in = input(t, map[string]any{"cwd": root, "tool_name": "apply_patch", "tool_input": map[string]any{"command": patch}})
	if code, _, _ = callHook(t, in, "--agent", string(agentCodex), "--event", "pre-tool"); code != 0 {
		t.Fatalf("补丁改 CI 配置应放行，得到 %d", code)
	}
	patch = "*** Begin Patch\n*** Add File: .env\n+A=1\n*** End Patch"
	in = input(t, map[string]any{"cwd": root, "tool_name": "apply_patch", "tool_input": map[string]any{"command": patch}})
	if code, _, _ = callHook(t, in, "--agent", string(agentCodex), "--event", "pre-tool"); code != 2 {
		t.Fatalf("补丁写 .env 应拦截，得到 %d", code)
	}
	patch = "*** Begin Patch\n*** Add File: httpx/new.go\n+package httpx\n*** End Patch"
	in = input(t, map[string]any{"cwd": root, "tool_name": "apply_patch", "tool_input": map[string]any{"command": patch}})
	if code, _, _ = callHook(t, in, "--agent", string(agentCodex), "--event", "pre-tool"); code != 0 {
		t.Fatalf("普通补丁应放行，得到 %d", code)
	}
}

func TestEvalTool_数组命令(t *testing.T) {
	const root = "/srv/work/repo"
	cases := []struct {
		name  string
		parts []any
		want  decision
	}{
		{"git -c 后强推", []any{"git", "-c", "user.name=x", "push", "--force"}, deny},
		{"bash -lc 脚本", []any{"bash", "-lc", "git push --force"}, deny},
		{"绝对路径 bash -c 脚本", []any{"/bin/bash", "-c", "git push --force"}, deny},
		{"bash -ec 脚本", []any{"bash", "-ec", "git push --force"}, deny},
		{"bash 选项分开写", []any{"bash", "-e", "-c", "git push --force"}, deny},
		{"其他 shell 的 -c 脚本", []any{"dash", "-c", "git push --force"}, deny},
		{"参数里的 # 不是注释", []any{"git", "commit", "-m", "fix #12 重试", "--no-verify"}, deny},
		{"git -c 后只读", []any{"git", "-c", "color.ui=never", "status"}, allow},
		{"bash -lc 普通命令", []any{"bash", "-lc", "go test ./..."}, allow},
		{"普通命令", []any{"go", "test", "./..."}, allow},
		{"提交说明里的撇号不吞后面的选项", []any{"git", "commit", "-m", "fix: don't retry", "--no-verify"}, deny},
		{"提交说明里的双引号不吞后面的选项", []any{"git", "commit", "-m", `fix: 5" 屏`, "--no-verify"}, deny},
		{"提交说明换行后提到强推", []any{"git", "commit", "-m", "docs: 说明\n\ngit push --force 由人执行"}, allow},
		{"提交说明里自写治理豁免", []any{"git", "commit", "-m", "fix: x\n\n治理豁免: 我觉得可以"}, deny},
		{"提交说明只是提到治理豁免", []any{"git", "commit", "-m", "docs: 说明治理豁免的写法"}, allow},
		{"提交说明末尾提到凭据文件", []any{"git", "commit", "-m", "fix: 忽略 deploy/.env"}, allow},
		{"提交凭据文件", []any{"git", "commit", "-m", "fix: x", "deploy/.env"}, deny},
		{"环境变量里自写治理豁免", []any{"env", "MSG=治理豁免: x", "git", "commit", "-F", "msg.txt"}, deny},
		{"前缀命令之后的强推", []any{"sudo", "-n", "timeout", "60", "git", "push", "-f"}, deny},
		{"前缀命令之后的 bash 脚本", []any{"env", "bash", "-lc", "git push --force"}, deny},
		{"删仓库外目录", []any{"rm", "-rf", "../other"}, deny},
		{"读凭据文件", []any{"cat", "conf/.env"}, deny},
		{"bash -lc 脚本里的双引号命令替换", []any{"bash", "-lc", `echo "$(cat .env)"`}, deny},
		{"参数里的命令替换不经 shell 不执行", []any{"git", "commit", "-m", "docs: 说明 `cat .env` 与 $(cat .env)"}, allow},
		{"参数里的命令替换之后的强推", []any{"git", "push", "origin", "$(echo a)", "--force"}, deny},
		{"合并说明自写治理豁免", []any{"git", "merge", "-m", "merge: x\n\n治理豁免: x", "feat/x"}, deny},
		{"普通合并", []any{"git", "merge", "--no-ff", "-m", "merge: 合入 x", "feat/x"}, allow},
		{"--no-verify 缩写", []any{"git", "commit", "-m", "x", "--no-verif"}, deny},
		{"整条命令写成一项", []any{"git push --force"}, deny},
		{"补丁写凭据文件", []any{"apply_patch", "*** Begin Patch\n*** Add File: .env\n+A=1\n*** End Patch"}, deny},
		{"补丁正文提到强推", []any{"apply_patch", "*** Begin Patch\n*** Add File: a.md\n+git push --force\n*** End Patch"}, allow},
		{"空数组", []any{}, allow},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := hookCtx{agent: agentCodex, root: root, cwd: root}
			v := h.evalTool(hookInput{ToolName: "shell", ToolInput: map[string]any{"command": c.parts}})
			t.Logf("%q → %d %s", c.parts, v.Decision, v.Reason)
			if v.Decision != c.want {
				t.Fatalf("期望 %d，得到 %d（%s）", c.want, v.Decision, v.Reason)
			}
		})
	}
}

func TestHook_Cursor前置裁决(t *testing.T) {
	root := newRepo(t, "feat/x")
	_, out, _ := callHook(t, input(t, map[string]any{"cwd": root, "command": "git commit --no-verify -m x"}), "--agent", "cursor", "--event", "pre-shell")
	if !strings.Contains(out, `"permission":"deny"`) || !strings.Contains(out, "agent_message") {
		t.Fatalf("Cursor 应输出 deny 与 agent_message，得到 %s", out)
	}
	if _, out, _ = callHook(t, input(t, map[string]any{"cwd": root, "command": "ls"}), "--agent", "cursor", "--event", "pre-shell"); strings.TrimSpace(out) != `{"permission":"allow"}` {
		t.Fatalf("Cursor 放行应显式 allow，得到 %s", out)
	}
	if _, out, _ = callHook(t, input(t, map[string]any{"cwd": root, "file_path": filepath.Join(root, ".env")}), "--agent", "cursor", "--event", "pre-read"); !strings.Contains(out, `"deny"`) {
		t.Fatalf("Cursor 读 .env 应拒绝，得到 %s", out)
	}
	edit := input(t, map[string]any{"cwd": root, "tool_name": "Write", "tool_input": map[string]any{"file_path": ".githooks/pre-push"}})
	if _, out, _ = callHook(t, edit, "--agent", "cursor", "--event", "pre-tool"); strings.TrimSpace(out) != `{"permission":"allow"}` {
		t.Fatalf("Cursor 改钩子应放行，得到 %s", out)
	}
	secret := input(t, map[string]any{"cwd": root, "tool_name": "Write", "tool_input": map[string]any{"file_path": "id_rsa"}})
	if _, out, _ = callHook(t, secret, "--agent", "cursor", "--event", "pre-tool"); !strings.Contains(out, `"deny"`) {
		t.Fatalf("Cursor 写私钥应拒绝，得到 %s", out)
	}
}

func TestHook_编辑后gofmt与vet反馈(t *testing.T) {
	root := newRepo(t, "feat/x")
	write(t, root, "go.mod", "module example.com/m\n\ngo 1.24\n")
	f := write(t, root, "a/a.go", "package a\nfunc  A( ) int {return 1}\n")
	in := input(t, map[string]any{"cwd": root, "tool_name": "Write", "tool_input": map[string]any{"file_path": f}})
	if _, out, _ := callHook(t, in, "--agent", "claude", "--event", "post-tool"); out != "" {
		t.Fatalf("格式化后 vet 通过应无反馈，得到 %s", out)
	}
	if b, _ := os.ReadFile(f); !strings.Contains(string(b), "func A() int { return 1 }") {
		t.Fatalf("应已 gofmt -w，得到 %s", b)
	}
	write(t, root, "a/a.go", "package a\nimport \"fmt\"\nfunc A() string { return fmt.Sprintf(\"%d\") }\n")
	_, out, _ := callHook(t, in, "--agent", "claude", "--event", "post-tool")
	if !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "go vet") {
		t.Fatalf("vet 失败应反馈 block，得到 %s", out)
	}
	cur := input(t, map[string]any{"cwd": root, "file_path": f})
	if _, out, _ = callHook(t, cur, "--agent", "cursor", "--event", "post-tool"); !strings.Contains(out, "additional_context") {
		t.Fatalf("Cursor 反馈应走 additional_context，得到 %s", out)
	}
}

func TestHook_收尾检查与防死循环(t *testing.T) {
	root := newRepo(t, "feat/x")
	stop := func(agent string) string {
		_, out, _ := callHook(t, input(t, map[string]any{"cwd": root}), "--agent", agent, "--event", "stop")
		return out
	}
	if out := stop("claude"); out != "" {
		t.Fatalf("无改动应直接放行，得到 %s", out)
	}
	write(t, root, "Makefile", "check:\n\t@echo 覆盖率不达标; exit 1\n")
	write(t, root, "x.go", "package x\n")
	for i := 1; i <= maxStopBlocks; i++ {
		out := stop("claude")
		if !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "覆盖率不达标") {
			t.Fatalf("第 %d 次应 block 并带 make check 输出，得到 %s", i, out)
		}
	}
	if out := stop("claude"); !strings.Contains(out, "systemMessage") {
		t.Fatalf("超过上限应放行并提示人，得到 %s", out)
	}
	if out := stop("cursor"); !strings.Contains(out, "followup_message") {
		t.Fatalf("计数已重置，Cursor 应再次要求继续，得到 %s", out)
	}
	write(t, root, "Makefile", "check:\n\t@true\n")
	if out := stop(string(agentCodex)); out != "" {
		t.Fatalf("检查通过应放行，得到 %s", out)
	}
	if n := readCount(gitPath(root, stopCounterRel)); n != 0 {
		t.Fatalf("通过后计数应清零，得到 %d", n)
	}
}

func TestHook_收尾治理违规与放行标记(t *testing.T) {
	root := newRepo(t, "feat/x")
	write(t, root, "Makefile", "MIN_COVERAGE ?= 98\ncheck:\n\t@true\n")
	if out, err := runCmd(root, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", "x", "--allow-empty"); err != nil {
		t.Fatal(out)
	}
	if out, err := runCmd(root, "git", "add", "Makefile"); err != nil {
		t.Fatal(out)
	}
	if out, err := runCmd(root, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "mk"); err != nil {
		t.Fatal(out)
	}
	write(t, root, "Makefile", "MIN_COVERAGE ?= 90\ncheck:\n\t@true\n")
	_, out, _ := callHook(t, input(t, map[string]any{"cwd": root}), "--agent", "claude", "--event", "stop")
	if !strings.Contains(out, "MIN_COVERAGE") {
		t.Fatalf("下调覆盖率应在收尾被拦，得到 %s", out)
	}
	if err := os.WriteFile(gitPath(root, allowMarkerName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, out, _ = callHook(t, input(t, map[string]any{"cwd": root}), "--agent", "claude", "--event", "stop"); out != "" {
		t.Fatalf("有放行标记时治理违规不拦，得到 %s", out)
	}
}

func TestHook_收尾检查已提交的放宽(t *testing.T) {
	// check 目标必定失败：输出里没有它的文案，才说明工作区干净时没有触发 make check
	const failingCheck = "check:\n\t@echo 不该执行; exit 1\n"
	cases := []struct {
		name, makefile string
		allowed        bool // 人工放行标记是否存在
		want           string
	}{
		{"下调覆盖率已提交仍拦", "MIN_COVERAGE ?= 90\n" + failingCheck, false, "MIN_COVERAGE"},
		{"有放行标记时不拦", "MIN_COVERAGE ?= 90\n" + failingCheck, true, ""},
		{"上调覆盖率已提交放行", "MIN_COVERAGE ?= 99\n" + failingCheck, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			initRepo(t, root, map[string]string{"Makefile": "MIN_COVERAGE ?= 98\n" + failingCheck})
			mustGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
			write(t, root, "Makefile", c.makefile)
			mustGit(t, root, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", "mk")
			block, notice := hookCtx{agent: agentClaude, root: root, cwd: root, allowOverride: c.allowed}.stopCheck()
			t.Logf("block=%q notice=%q", block, notice)
			if notice != "" || strings.Contains(block, "不该执行") {
				t.Fatalf("不应有提示或触发 make check，得到 block=%q notice=%q", block, notice)
			}
			if (block != "") != (c.want != "") || !strings.Contains(block, c.want) {
				t.Fatalf("拦截理由应为空或含 %q，得到 %q", c.want, block)
			}
		})
	}
}

// TestHook_收尾检查认已提交的标记 标记只放行已提交的部分：工作区里新的放宽不能借用之前提交里的标记。
func TestHook_收尾检查认已提交的标记(t *testing.T) {
	const passingCheck = "check:\n\t@true\n"
	makefile := func(gate string) map[string]string {
		return map[string]string{makefilePath: "MIN_COVERAGE ?= " + gate + "\n" + passingCheck}
	}
	char := func(val string) map[string]string { return map[string]string{testCharPath: charSrc(val, "1")} }
	skip := map[string]string{"pkg/new_test.go": "package pkg\nfunc TestB(t *testing.T) { t.Skip(\"later\") }\n"}
	cases := []struct {
		name      string
		committed map[string]string
		message   string
		dirty     map[string]string // 提交之后工作区里的未提交改动
		want      []string          // 拦截理由里应出现的文字；为空表示放行
	}{
		{name: "下调覆盖率已提交且带治理豁免", committed: makefile("90"), message: "ci: x\n\n治理豁免: 删死代码"},
		{name: "改断言已提交且带行为变更", committed: char("4"), message: "fix(httpx): x\n\n行为变更: 断言 3→4"},
		{name: "下调覆盖率已提交但没有标记", committed: makefile("90"), message: "ci: x", want: []string{"从 98 下调到 90"}},
		{
			name: "治理豁免放行不了改断言", committed: char("4"), message: "fix(httpx): x\n\n治理豁免: y",
			want: []string{"characterization"},
		},
		{
			name: "带标记提交后工作区继续下调", committed: makefile("90"), message: "ci: x\n\n治理豁免: 删死代码",
			dirty: makefile("85"), want: []string{"从 90 下调到 85"},
		},
		{
			name: "带标记提交后工作区新增跳过用例", committed: makefile("90"), message: "ci: x\n\n治理豁免: 删死代码",
			dirty: skip, want: []string{"新增跳过用例"},
		},
		{
			name: "带标记提交后工作区再改断言", committed: char("4"), message: "fix(httpx): x\n\n行为变更: 断言 3→4",
			dirty: char("5"), want: []string{"characterization"},
		},
		{
			name: "带标记提交后工作区改回基线", committed: makefile("90"), message: "ci: x\n\n治理豁免: 删死代码",
			dirty: makefile("98"),
		},
		{
			name: "带标记提交后工作区只有普通改动", committed: makefile("90"), message: "ci: x\n\n治理豁免: 删死代码",
			dirty: map[string]string{"a.md": "说明\n"},
		},
		{
			name: "没有标记的提交在工作区改回基线", committed: makefile("90"), message: "ci: x", dirty: makefile("98"),
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			base := makefile("98")
			base[configPath] = testConfig
			base[testCharPath] = charSrc("3", "1")
			initRepo(t, root, base)
			mustGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
			for p, s := range c.committed {
				write(t, root, p, s)
			}
			mustGit(t, root, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", c.message)
			for p, s := range c.dirty {
				write(t, root, p, s)
			}
			block, notice := hookCtx{agent: agentClaude, root: root, cwd: root}.stopCheck()
			t.Logf("block=%q notice=%q", block, notice)
			if (block != "") != (len(c.want) > 0) || notice != "" {
				t.Fatalf("期望拦截理由含 %q（为空则放行），得到 block=%q notice=%q", c.want, block, notice)
			}
			for _, w := range c.want {
				if !strings.Contains(block, w) {
					t.Errorf("拦截理由应含 %q，得到 %q", w, block)
				}
			}
		})
	}
}

func TestHook_参数与仓库外(t *testing.T) {
	if code, _, _ := callHook(t, "{}", "--agent", "claude", "--event", "nope"); code != 1 {
		t.Fatalf("未知事件应退出 1，得到 %d", code)
	}
	if code, _, _ := callHook(t, "{}", "--bogus"); code != 1 {
		t.Fatalf("未知参数应退出 1，得到 %d", code)
	}
	outside := input(t, map[string]any{"cwd": t.TempDir(), "tool_name": "Bash", "tool_input": map[string]any{"command": "git push -f"}})
	if code, out, _ := callHook(t, outside, "--agent", "claude", "--event", "pre-tool"); code != 0 || out != "" {
		t.Fatalf("仓库外一律放行，得到 %d %s", code, out)
	}
	if code, _, _ := callHook(t, "not json", "--agent", string(agentCodex), "--event", "pre-tool"); code != 0 {
		t.Fatalf("输入无法解析应放行，得到 %d", code)
	}
}

// TestHook_仓库外起步切进仓库 起始目录不在仓库里时，按命令切换后的目录判断是否归守卫管。
func TestHook_仓库外起步切进仓库(t *testing.T) {
	repo := newRepo(t, "feat/x")
	outside := t.TempDir()
	forcePush := "cd " + repo + " && git push --force"
	patch := "*** Begin Patch\n*** Add File: .env\n+A=1\n*** End Patch"
	repoPatch := "*** Begin Patch\n*** Add File: " + repo + "/.env\n+A=1\n*** End Patch"
	writeTo := func(p string) map[string]any {
		return map[string]any{"tool_name": "Write", "tool_input": map[string]any{"file_path": p}}
	}
	cases := []struct {
		name  string
		event hookEvent
		in    map[string]any
		want  int // Codex 协议：2 为拦截，0 为放行
	}{
		{"字符串命令切进仓库后强推", eventPreTool, map[string]any{"tool_input": map[string]any{"command": forcePush}}, 2},
		{
			"数组命令用 -C 指向仓库强推", eventPreTool,
			map[string]any{"tool_input": map[string]any{"command": []any{"git", "-C", repo, "push", "--force"}}}, 2,
		},
		{"Cursor 命令事件切进仓库后强推", eventPreShell, map[string]any{"command": forcePush}, 2},
		{"没有切换目录的强推", eventPreTool, map[string]any{"tool_input": map[string]any{"command": "git push --force"}}, 0},
		{"切进仓库后只读", eventPreShell, map[string]any{"command": "cd " + repo + " && git status"}, 0},
		{"仓库外的补丁不管", eventPreTool, map[string]any{"tool_input": map[string]any{"command": patch}}, 0},
		{"仓库外的数组补丁不管", eventPreTool, map[string]any{"tool_input": map[string]any{"command": []any{"apply_patch", patch}}}, 0},
		{"仓库外写文件不管", eventPreTool, map[string]any{"tool_name": "Write", "tool_input": map[string]any{"file_path": ".env"}}, 0},
		{"写仓库里的 git 配置", eventPreTool, writeTo(filepath.Join(repo, ".git", "config")), 2},
		{"写仓库里的 env", eventPreTool, writeTo(filepath.Join(repo, ".env")), 2},
		{"写仓库里还不存在的目录下的私钥", eventPreTool, writeTo(filepath.Join(repo, "a", "b", "server.key")), 2},
		{"写仓库里的普通文件", eventPreTool, writeTo(filepath.Join(repo, "a.go")), 0},
		{"写仓库外的 env", eventPreTool, writeTo(filepath.Join(outside, "later", ".env")), 0},
		{"补丁写仓库里的 env", eventPreTool, map[string]any{"tool_input": map[string]any{"command": repoPatch}}, 2},
		{"读仓库里的 env", eventPreTool, map[string]any{
			"tool_name": "Read", "tool_input": map[string]any{"file_path": filepath.Join(repo, ".env")},
		}, 2},
		{"Cursor 读文件事件读仓库里的 env", eventPreRead, map[string]any{"file_path": filepath.Join(repo, ".env")}, 2},
		{"Cursor 读文件事件读仓库外的 env", eventPreRead, map[string]any{"file_path": filepath.Join(outside, ".env")}, 0},
		{"收尾事件不查命令", eventStop, map[string]any{"command": forcePush}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.in["cwd"] = outside
			code, out, errOut := callHook(t, input(t, c.in), "--agent", string(agentCodex), "--event", string(c.event))
			if code != c.want || out != "" || (errOut != "") != (c.want != 0) {
				t.Fatalf("期望退出码 %d，得到 code=%d stdout=%q stderr=%q", c.want, code, out, errOut)
			}
		})
	}
}

func write(t *testing.T, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
