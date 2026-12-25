package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// agentKind 是钩子的调用方。三家输入输出格式不同，裁决逻辑相同。
type agentKind string

const (
	agentClaude agentKind = "claude"
	agentCursor agentKind = "cursor"
	agentCodex  agentKind = "codex"
)

// hookEvent 是 agentguard 自己的事件名，各家配置把原生事件映射到这里。
type hookEvent string

const (
	eventPreTool  hookEvent = "pre-tool"  // Claude / Codex PreToolUse，Cursor preToolUse
	eventPreShell hookEvent = "pre-shell" // Cursor beforeShellExecution
	eventPreRead  hookEvent = "pre-read"  // Cursor beforeReadFile
	eventPostTool hookEvent = "post-tool" // Claude / Codex PostToolUse，Cursor afterFileEdit
	eventStop     hookEvent = "stop"      // 三家的 Stop / stop
)

const (
	// maxStopBlocks：收尾检查连续拦截的上限，超过即放行并提示，防止 agent 修不好时无限循环。
	maxStopBlocks  = 3
	stopCounterRel = "agent-guard-stop-blocks"
	checkTimeout   = 5 * time.Minute
	feedbackTail   = 40
	toolsModuleRel = "tools/agentguard"
)

// hookInput 是三家钩子 stdin JSON 的并集，缺的字段为零值。
type hookInput struct {
	ToolName  string         `json:"tool_name"`
	ToolInput map[string]any `json:"tool_input"`
	Command   string         `json:"command"`   // Cursor beforeShellExecution
	FilePath  string         `json:"file_path"` // Cursor afterFileEdit / beforeReadFile
	Cwd       string         `json:"cwd"`
}

// runHook 读 stdin 的钩子 JSON，裁决后按对应 agent 的协议输出。
// 输入 args：--agent claude|cursor|codex、--event pre-tool|pre-shell|pre-read|post-tool|stop。
// 返回：进程退出码。Codex 拦截用 2；其余情况 0（裁决写在 stdout JSON 里）；参数错误 1。
// 本钩子只管仓库里的操作：起始目录不在 git 仓库内时，只查切进仓库再执行的 git 命令与目标在仓库里的文件读写。
func runHook(args []string) int {
	fs := flag.NewFlagSet("hook", flag.ContinueOnError)
	agent := fs.String("agent", "", "claude|cursor|codex")
	event := fs.String("event", "", "pre-tool|pre-shell|pre-read|post-tool|stop")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	raw, _ := io.ReadAll(os.Stdin)
	var in hookInput
	_ = json.Unmarshal(raw, &in) // 解析失败按空输入处理：放行
	cwd := in.Cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	root, err := repoRoot(cwd)
	if err != nil {
		h := hookCtx{agent: agentKind(*agent), cwd: cwd}
		if v := h.evalOutside(hookEvent(*event), in); v.Decision != allow {
			return h.emitPre(v)
		}
		return 0
	}
	h := hookCtx{agent: agentKind(*agent), root: root, cwd: cwd,
		allowOverride: fileExists(gitPath(root, allowMarkerName))}

	switch hookEvent(*event) {
	case eventPreTool:
		return h.emitPre(h.evalTool(in))
	case eventPreShell:
		return h.emitPre(evalShell(in.Command, cwd, root))
	case eventPreRead:
		return h.emitPre(evalRead(in.FilePath))
	case eventPostTool:
		return h.emitPost(h.postEdit(editedPaths(in)))
	case eventStop:
		return h.emitStop(h.stopCheck())
	default:
		_, _ = fmt.Fprintln(os.Stderr, "agentguard hook: 未知事件 "+*event)
		return 1
	}
}

type hookCtx struct {
	agent         agentKind
	root, cwd     string // root 为空表示 cwd 不在仓库里
	allowOverride bool
}

// evalOutside 裁决起始目录不在仓库里的一次操作。
// 命令切进仓库之后是否归守卫管，由 workDirs.ownsGit 判断；读写文件按目标的绝对路径判断，见 edit 与 read。
func (h hookCtx) evalOutside(event hookEvent, in hookInput) verdict {
	switch event {
	case eventPreTool:
		return h.evalTool(in)
	case eventPreShell:
		return evalShell(in.Command, h.cwd, h.root)
	case eventPreRead:
		return h.read(in.FilePath)
	default:
		return allowVerdict
	}
}

// edit 裁决写一个文件；起始目录不在仓库里时，目标也不在任何仓库里就放行。
func (h hookCtx) edit(path string) verdict {
	if h.root == "" && !pathInRepo(resolvePath(path, h.cwd)) {
		return allowVerdict
	}
	return evalEdit(path, h.cwd, h.root)
}

// read 裁决读一个文件，归属的判断同 edit。
func (h hookCtx) read(path string) verdict {
	if h.root == "" && !pathInRepo(resolvePath(path, h.cwd)) {
		return allowVerdict
	}
	return evalRead(path)
}

// evalTool 按工具输入的形状裁决：有 command 走 shell（或 Codex 补丁），有文件路径走读 / 写。
func (h hookCtx) evalTool(in hookInput) verdict {
	text, words := commandOf(in.ToolInput)
	switch {
	case len(words) > 0:
		return h.evalWords(words)
	case text != "":
		return h.evalCommand(text)
	}
	if p := pathOf(in.ToolInput); p != "" {
		if isReadTool(in.ToolName) {
			return h.read(p)
		}
		return h.edit(p)
	}
	return allowVerdict
}

// evalCommand 裁决一条命令文本：Codex 补丁逐个查涉及的文件，其余按 shell 命令查。
func (h hookCtx) evalCommand(cmd string) verdict {
	if !isPatch(cmd) {
		return evalShell(cmd, h.cwd, h.root)
	}
	worst := allowVerdict
	for _, p := range patchPaths(cmd) {
		worst = stricter(worst, h.edit(p))
	}
	return worst
}

// evalWords 裁决参数数组形式的命令。
// 数组本来就是切好的词，不经 shell 解析：撇号、# 与换行都是参数内容，拼回文本再切会吞掉后面的选项，或把提交说明当成命令。
// 输入 words：非空的参数数组，首项是程序名。
// 返回：最严格的一条裁决。shell 的 -c / -lc 只查脚本；dash、su 等不在 shell 名单里的程序也用 -c 传脚本，
// 第三项要另外查一次；数组里的 Codex 补丁按涉及的文件查；整条命令写成一项时按命令文本查。
func (h hookCtx) evalWords(words []string) verdict {
	if len(words) == 1 {
		return h.evalCommand(words[0])
	}
	hasScript := len(words) >= 3 && (words[1] == "-c" || words[1] == "-lc")
	if hasScript && isShellName(words[0]) {
		return h.evalCommand(words[2])
	}
	dirs := workDirs{origin: h.cwd, current: h.cwd}
	worst := evalSegments(strings.Join(words, " "), []segment{{words: words}}, dirs, h.root)
	if hasScript {
		worst = stricter(worst, h.evalCommand(words[2]))
	}
	for _, w := range words {
		if isPatch(w) {
			worst = stricter(worst, h.evalCommand(w))
		}
	}
	return worst
}

func stricter(a, b verdict) verdict {
	if b.Decision > a.Decision {
		return b
	}
	return a
}

func isReadTool(name string) bool {
	switch name {
	case "Read", "Grep", "Glob", "LS", "NotebookRead":
		return true
	}
	return false
}

// commandOf 取工具输入里的命令。
// 输入 ti：command 字段是字符串，或 Codex 的参数数组（如 ["bash","-lc","..."]）。
// 返回：字符串形式放在 text，数组形式放在 words，至多一个非空；没有命令或数组各项都为空时两者都为空。
func commandOf(ti map[string]any) (text string, words []string) {
	switch c := ti["command"].(type) {
	case string:
		return c, nil
	case []any:
		for _, x := range c {
			words = append(words, fmt.Sprint(x))
		}
	}
	if strings.Join(words, "") == "" {
		return "", nil
	}
	return "", words
}

// pathOf 取工具输入里的目标文件路径（兼容三家不同的字段名）。
func pathOf(ti map[string]any) string {
	for _, k := range []string{"file_path", "notebook_path", "path", "target_file", "filePath"} {
		if s, ok := ti[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// editedPaths 取本次编辑涉及的文件：Cursor afterFileEdit 在顶层，Claude / Codex 在 tool_input 或补丁里。
func editedPaths(in hookInput) []string {
	if in.FilePath != "" {
		return []string{in.FilePath}
	}
	text, words := commandOf(in.ToolInput)
	for _, cmd := range append(words, text) {
		if isPatch(cmd) {
			return patchPaths(cmd)
		}
	}
	if p := pathOf(in.ToolInput); p != "" {
		return []string{p}
	}
	return nil
}

// postEdit 对改过的 Go 文件 gofmt -w 并 go vet 所在包；改到治理相关文件时顺带跑治理检查。
// 返回：需要反馈给 agent 的问题文本；没有问题返回空串。
func (h hookCtx) postEdit(paths []string) string {
	var problems []string
	vetDirs := map[string]bool{}
	governanceTouched := false
	for _, p := range paths {
		abs := resolvePath(p, h.cwd)
		if !within(abs, h.root) || !fileExists(abs) {
			continue
		}
		rel, _ := filepath.Rel(h.root, abs)
		rel = filepath.ToSlash(rel)
		if strings.HasSuffix(rel, ".go") {
			if out, err := runCmd(h.root, "gofmt", "-w", abs); err != nil {
				problems = append(problems, "gofmt 失败："+out)
			}
			vetDirs[filepath.Dir(abs)] = true
		}
		if rel == makefilePath || rel == golangciPath || strings.HasSuffix(rel, "_test.go") {
			governanceTouched = true
		}
	}
	for dir := range vetDirs {
		modRoot := h.root
		if within(dir, filepath.Join(h.root, toolsModuleRel)) {
			modRoot = filepath.Join(h.root, toolsModuleRel)
		}
		rel, _ := filepath.Rel(modRoot, dir)
		if out, err := runCmd(modRoot, "go", "vet", "./"+filepath.ToSlash(rel)); err != nil {
			problems = append(problems, "go vet 未通过：\n"+tail(out, feedbackTail))
		}
	}
	if governanceTouched {
		for _, v := range collectViolations(h.root, resolveBase(h.root, ""), true) {
			problems = append(problems, "治理守卫："+v.String())
		}
	}
	return strings.Join(problems, "\n")
}

// stopCheck 是回合收尾检查：治理守卫 + 有未提交 Go 改动时 make check。
// 治理守卫对比的是 merge-base，工作区干净时也要跑：放宽可能已经提交。豁免标记怎么认见 stopViolations。
// 返回：block 为需要 agent 继续修复的理由；notice 为放弃拦截时给人看的提示。两者至多一个非空。
func (h hookCtx) stopCheck() (block, notice string) {
	counter := gitPath(h.root, stopCounterRel)
	changed := changedPaths(h.root)
	var problems []string
	if !h.allowOverride {
		for _, v := range stopViolations(h.root) {
			problems = append(problems, "治理守卫："+v.String())
		}
	}
	if anyGoChange(changed) {
		if out, err := runCmd(h.root, "make", "check"); err != nil {
			problems = append(problems, "make check 未通过：\n"+tail(out, feedbackTail))
		}
	}
	if anyUnder(changed, toolsModuleRel+"/") {
		if out, err := runCmd(h.root, "make", "tools-check"); err != nil {
			problems = append(problems, "make tools-check 未通过：\n"+tail(out, feedbackTail))
		}
	}
	if len(problems) == 0 {
		writeCount(counter, 0)
		return "", ""
	}
	n := readCount(counter) + 1
	if n > maxStopBlocks {
		writeCount(counter, 0)
		return "", fmt.Sprintf("agentguard：收尾检查连续 %d 次未通过，已停止拦截。请人工核对：\n%s", maxStopBlocks, strings.Join(problems, "\n"))
	}
	writeCount(counter, n)
	return fmt.Sprintf("agentguard 收尾检查未通过（第 %d/%d 次）。请修复后再结束；确实无法修复时，停止尝试并如实告诉用户哪些检查失败、原因是什么。\n%s",
		n, maxStopBlocks, strings.Join(problems, "\n")), ""
}

// stopViolations 收集回合收尾要拦的治理违规：已提交的部分认提交说明里的标记，未提交的部分不认。
// 人写进提交说明的标记在推送前就该生效，否则此后每个回合都会被拦；但它只管已提交的内容，
// agent 不能借它往工作区里再加新的放宽。
// 输入 root：仓库根。
// 返回：标记没有放行的违规，加上已被标记放行的那几类里、相对 HEAD 仍存在的违规（即未提交的放宽）。
func stopViolations(root string) []violation {
	base := resolveBase(root, "")
	marks := commitMessages(root, base)
	vs := collectViolations(root, base, true)
	blocking := filterOverridden(vs, marks)
	if len(blocking) == len(vs) {
		return vs
	}
	uncommitted := collectViolations(root, "HEAD", true)
	unmarked := filterOverridden(uncommitted, marks)
	for _, v := range uncommitted {
		if !contains(unmarked, v) {
			blocking = append(blocking, v)
		}
	}
	return blocking
}

// emitPre 按 agent 协议输出前置裁决。只有放行 / 拒绝两档，不弹人工确认框。
func (h hookCtx) emitPre(v verdict) int {
	switch h.agent {
	case agentClaude:
		if v.Decision == allow {
			return 0
		}
		printJSON(map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": "agentguard：" + v.Reason}})
		return 0
	case agentCursor:
		perm := "allow"
		if v.Decision != allow {
			perm = "deny"
		}
		out := map[string]any{"permission": perm}
		if v.Reason != "" {
			out["user_message"] = "agentguard：" + v.Reason
			out["agent_message"] = "agentguard：" + v.Reason
		}
		printJSON(out)
		return 0
	default: // codex 及未知 agent：退出码 2 + stderr 即拦截
		if v.Decision == allow {
			return 0
		}
		_, _ = fmt.Fprintln(os.Stderr, "agentguard："+v.Reason)
		return 2
	}
}

// emitPost 把编辑后发现的问题反馈给 agent（不撤销编辑）。
func (h hookCtx) emitPost(feedback string) int {
	if feedback == "" {
		return 0
	}
	switch h.agent {
	case agentCursor:
		printJSON(map[string]any{"additional_context": "agentguard：" + feedback})
	default:
		printJSON(map[string]any{"decision": "block", "reason": "agentguard：" + feedback})
	}
	return 0
}

// emitStop 输出收尾裁决：block 非空则要求 agent 继续；notice 非空则提示人。
func (h hookCtx) emitStop(block, notice string) int {
	switch {
	case block != "" && h.agent == agentCursor:
		printJSON(map[string]any{"followup_message": block})
	case block != "":
		printJSON(map[string]any{"decision": "block", "reason": block})
	case notice != "" && h.agent == agentClaude:
		printJSON(map[string]any{"systemMessage": notice})
	case notice != "":
		_, _ = fmt.Fprintln(os.Stderr, notice)
	}
	return 0
}

// changedPaths 列出相对 HEAD 的未提交改动（含未跟踪文件），仓库相对路径。
func changedPaths(root string) []string {
	out, err := gitRaw(root, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil
	}
	var paths []string
	for l := range strings.SplitSeq(out, "\n") {
		if len(l) < 4 {
			continue
		}
		p := l[3:]
		if i := strings.LastIndex(p, " -> "); i >= 0 {
			p = p[i+4:]
		}
		paths = append(paths, strings.Trim(p, `"`))
	}
	return paths
}

func anyGoChange(paths []string) bool {
	for _, p := range paths {
		if strings.HasSuffix(p, ".go") || filepath.Base(p) == "go.mod" || filepath.Base(p) == "go.sum" {
			return true
		}
	}
	return false
}

func anyUnder(paths []string, prefix string) bool {
	for _, p := range paths {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// runCmd 在 dir 下执行命令，合并 stdout / stderr 返回；超过 checkTimeout 视为失败。
func runCmd(dir, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

// tail 取 s 的最后 n 行。
func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func fileExists(p string) bool {
	if p == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}

func readCount(p string) int {
	b, err := os.ReadFile(p)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

func writeCount(p string, n int) {
	if p == "" {
		return
	}
	if n == 0 {
		_ = os.Remove(p)
		return
	}
	_ = os.WriteFile(p, []byte(strconv.Itoa(n)), 0o600)
}

func printJSON(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}
