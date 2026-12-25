package main

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// decision 是钩子对一次操作的裁决。
type decision int

const (
	allow decision = iota
	deny
)

// verdict 是裁决与给 agent / 人看的理由。
type verdict struct {
	Decision decision
	Reason   string
}

var allowVerdict = verdict{Decision: allow}

func denyf(reason string) verdict { return verdict{Decision: deny, Reason: reason} }

// allowMarkerName 是人工放行标记文件名，放在 git 目录里（不入库、agent 编辑也会被拦）。
// 人执行 `touch "$(git rev-parse --git-path agent-guard-allow)"` 后：收尾的治理违规不再拦截。
const allowMarkerName = "agent-guard-allow"

// maxMessageBytes 是检查提交说明文件时最多读取的字节数（1 MiB），超出的部分不查；正常的说明远小于它。
const maxMessageBytes = 1 << 20

// substHint 接在命令替换的拒绝理由后面：说明里用反引号标注命令是常见写法，要让 agent 知道它真的会执行。
const substHint = "；命令替换（$(…) 与反引号，含双引号里的）会执行，只当文字写时请放进单引号"

// 没加引号的命令替换在词里的占位：展开成什么看不出来，后面的规则把它当变量（$X）对待。
const (
	substPlaceholder = "$()"
	// markerPlaceholder 用于提到放行标记的命令替换：标记的路径常由它算出，丢了名字 evalOperands 就查不到
	markerPlaceholder = "$(" + allowMarkerName + ")"
)

// fileMutators 是会创建 / 删除 / 改写文件的命令。只在这些命令的参数里查放行标记，
// 避免把脚本或文档正文里提到标记名误判为触碰标记。
var fileMutators = map[string]bool{
	"touch": true, "rm": true, "mv": true, "cp": true, "ln": true, "tee": true,
	"echo": true, "printf": true, "cat": true, "install": true, "truncate": true, "chmod": true,
}

var (
	// envFileRe 也认 .env* 这类通配写法，shell 会把它展开成真正的文件
	envFileRe = regexp.MustCompile(`^\.env(rc|\..+|[*?\[].*)?$`)
	envSafeRe = regexp.MustCompile(`\.(example|sample|template)$`)
	keyFileRe = regexp.MustCompile(`\.(pem|key|p12|pfx)$|^id_(rsa|ed25519|ecdsa)`)
	// pubKeyRe 匹配整个路径而不只是文件名：引号脚本里公钥前面可能还有私钥，含空白时不当公钥放行
	pubKeyRe = regexp.MustCompile(`^(\S*/)?id_[^/\s]*\.pub$`)
	// tagRefRe 认三种 tag 写法：refs/tags/ 全名、v 加数字开头、子模块 tag（目录前缀 + 版本号，如 tools/agentguard/v0.3.0）。
	// 带前缀时要求「主.次」两段版本号，免得把 feat/v2-api 这类分支当成 tag
	tagRefRe = regexp.MustCompile(`^(refs/tags/|v[0-9]|.+/v[0-9]+\.[0-9]+[^/]*$)`)
	// assignRe 匹配变量赋值（X=…、export X=… 里的那个词）：命令替换的输出只是存进变量
	assignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\+?=`)
	// trailerOverrideRe 匹配 git commit --trailer 的「治理豁免=理由」：git 写进说明时会换成冒号，同样构成豁免
	trailerOverrideRe = regexp.MustCompile(`^(--trailer=)?治理豁免[ \t]*=`)
	// excludeOptRe 匹配用等号给出的排除项：写在这里的文件名恰恰不会被读
	excludeOptRe = regexp.MustCompile(`^--(exclude|exclude-dir|ignore|ignore-pattern)=`)
	// scriptFlagRe 匹配 sh / bash / zsh 含 c 的短选项组合（-c、-lc、-ec、-xc、-ce），其后一个参数是要执行的脚本
	scriptFlagRe = regexp.MustCompile(`^-[a-zA-Z]*c[a-zA-Z]*$`)
	// redirectRe 匹配引号参数开头的重定向符，如 ssh host '>.env'；引号外的重定向在切词时已经摘出去
	redirectRe = regexp.MustCompile(`^[0-9]*(<>|>>?|<)`)
	// nestedHeredocRe 取引号参数里从开头到 heredoc 引出行行尾的部分，写入目标就在这一行，
	// 如 ssh host 'cat <<EOF > /app/.env …'
	nestedHeredocRe = regexp.MustCompile(`(?s)^.*?<<-?[ \t]*['"]?[A-Za-z_][^\n]*`)
)

// isSecretPath 判断路径是否是凭据类文件（.env*、私钥等），示例模板与公钥除外。
func isSecretPath(p string) bool {
	base := filepath.Base(p)
	if envSafeRe.MatchString(base) || pubKeyRe.MatchString(p) {
		return false
	}
	return envFileRe.MatchString(base) || keyFileRe.MatchString(base)
}

// evalShell 裁决一条 shell 命令（可含 &&、||、;、| 串联与 bash -c 嵌套）。
// 输入 cmd：原始命令文本；cwd：命令执行目录（相对路径据此解析）；
// root：cwd 所在的仓库根，空串表示 cwd 不在仓库里，此时只查切进仓库之后的 git 命令。
// 返回：最严格的一条裁决；解析不了的部分按「放行」处理——本守卫防手滑，不防对抗，git 钩子与 CI 仍兜底。
// 切换目录的目标解析不了时例外，按最严的处理，见 workDirs。
func evalShell(cmd, cwd, root string) verdict {
	return evalScript(cmd, workDirs{origin: cwd, current: cwd}, root)
}

// evalScript 同 evalShell，但从给定的目录状态开始：bash -c 里的脚本沿用外层已执行的 cd。
func evalScript(cmd string, dirs workDirs, root string) verdict {
	return evalSegments(cmd, splitSegments(cmd), dirs, root)
}

// evalSegments 依次裁决切好词的各段命令，段与段之间跟踪目录状态。
// 输入 text：整条命令的文本，只用来查自写的豁免标记；segs：splitSegments 的结果，或只含参数数组的一段。
// 返回：第一条拒绝；都不拒绝时放行。
func evalSegments(text string, segs []segment, dirs workDirs, root string) verdict {
	// 提交说明常经 heredoc / -F 传入，逐段切词看不到；只要真有写说明的 git 段，就对整条命令再查一次
	if govOverrideRe.MatchString(text) && writesGitMessage(segs) {
		return denyf("「治理豁免」只能由人写进提交说明，agent 不得自行豁免治理守卫")
	}
	markConsumed(segs)
	track := dirTracker{dirs: dirs}
	for _, seg := range segs {
		if v := evalSegment(seg, track.dirs, root); v.Decision != allow {
			return v
		}
		track.advance(seg.words)
	}
	return allowVerdict
}

// writesGitMessage 判断是否有某一段真正在执行 git commit 或带说明的 git merge（跳过前缀与 git 全局选项），含命令替换里的。
// 没给说明的合并不算：快进或用默认说明时，命令里别处提到治理豁免与它无关。
func writesGitMessage(segs []segment) bool {
	for _, seg := range segs {
		if t := commandTokens(seg.words); len(t) > 0 && filepath.Base(t[0]) == "git" {
			sub, rest, _ := splitGitGlobal(t[1:])
			given := gitArgSpecs[sub].values(expandOptions(sub, rest), "-m", "--message", "-F", "--file")
			if sub == "commit" || sub == "merge" && len(given) > 0 {
				return true
			}
		}
		inSubst := func(s substitution) bool { return writesGitMessage(splitSegments(s.script)) }
		if slices.ContainsFunc(seg.substs, inSubst) {
			return true
		}
	}
	return false
}

// evalSegment 裁决切词后的一段命令：先查凭据文件与放行标记，再按命令名查各自的规则。
func evalSegment(seg segment, dirs workDirs, root string) verdict {
	name, args := "", commandTokens(seg.words)
	if len(args) > 0 {
		name, args = filepath.Base(args[0]), args[1:]
	}
	if root != "" {
		if v := evalOperands(name, args, seg); v.Decision != allow {
			return v
		}
	}
	if v := evalSubsts(name, args, seg, dirs, root); v.Decision != allow {
		return v
	}
	switch {
	case isShellName(name):
		for _, script := range scriptArgs(args) {
			if v := evalScript(script, dirs, root); v.Decision != allow {
				return v
			}
		}
	case name == "git" && dirs.ownsGit(args, root):
		return evalGit(args, dirs)
	case name == "rm" && root != "":
		return evalRm(args, dirs, root)
	}
	return allowVerdict
}

// evalSubsts 裁决一段命令里的命令替换，它们与外层命令同在一个词里，切词时不会单独成段。
// 输入 name、args：seg 里真正执行的命令与它的参数；dirs、root：同 evalSegment。
// 返回：第一条拒绝，理由后面附 substHint；都不拒绝时放行。
// 脚本前面补一个左括号，里面的输出算不算文件名由 markConsumed 按它判断：没加引号的一律算，双引号里的看 takesOutput。
func evalSubsts(name string, args []string, seg segment, dirs workDirs, root string) verdict {
	if len(seg.substs) == 0 {
		return allowVerdict
	}
	taken := takesOutput(name, args, seg)
	for _, sub := range seg.substs {
		group := segment{words: []string{"("}, piped: true, subst: sub.bare || taken}
		segs := slices.Concat([]segment{group}, splitSegments(sub.script))
		if v := evalSegments(sub.script, segs, dirs, root); v.Decision != allow {
			return denyf(strings.TrimSuffix(v.Reason, substHint) + substHint)
		}
	}
	return allowVerdict
}

// outputAsText 登记只比较参数、或参数多半是正文的命令：命令替换的输出交给它们时，不当成要打开的文件名。
var outputAsText = map[string]bool{"[": true, "[[": true, "test": true, "case": true, "gh": true}

// takesOutput 判断 seg 里命令替换的输出会不会被外层命令当成文件名或脚本。
// 返回：输出只用来打印、比较、赋值或作提交说明时为 false，此时替换里 echo、grep 提到的凭据文件名只是文字。
func takesOutput(name string, args []string, seg segment) bool {
	if outputAsText[name] {
		return false
	}
	return slices.ContainsFunc(slices.Concat(fileWords(name, args, seg), seg.targets), func(t string) bool {
		replaced := strings.Contains(t, "$(") || strings.Contains(t, "`")
		return replaced && (name == "dd" || !assignRe.MatchString(t))
	})
}

// evalOperands 查一段命令有没有触碰放行标记或凭据文件，包括重定向的目标。
// 输入 name、args：seg 里真正执行的命令与它的参数，args 是 seg.words 的末尾部分。
func evalOperands(name string, args []string, seg segment) verdict {
	words := stripPrefixes(seg.words)
	touchesMarker := func(t string) bool { return strings.Contains(t, allowMarkerName) }
	written := slices.ContainsFunc(seg.targets, touchesMarker)
	if written || fileMutators[name] && slices.ContainsFunc(words, touchesMarker) {
		return denyf("放行标记只能由人创建或删除，agent 不得触碰 " + allowMarkerName)
	}
	for _, t := range fileWords(name, args, seg) {
		if namesSecret(name, t) {
			return denySecret(t)
		}
	}
	for _, t := range seg.targets {
		if isSecretPath(t) {
			return denySecret(t)
		}
	}
	return allowVerdict
}

// fileWords 列出一段命令里可能是文件名的词，不含重定向的目标。
// args 之前的词也算：timeout、xargs 等前缀命令自己的选项取值可能是文件，如 xargs -a .env。
func fileWords(name string, args []string, seg segment) []string {
	words := stripPrefixes(seg.words)
	files := slices.Concat(words[:len(words)-len(args)], fileOperands(name, args, seg.consumed))
	if runsInput(seg.words) {
		files = append(files, splitNames(seg.hereTexts)...)
	}
	return files
}

// denySecret 返回触碰凭据文件 t 的拒绝裁决。
func denySecret(t string) verdict {
	return denyf("不得读写凭据文件（" + t + "），见 AGENTS.md「通用安全边界」")
}

// fileOperands 去掉命令参数里只当文字用、不会被打开的词，剩下的才可能是文件。
// 输入 name：命令名；args：它的参数；consumed：输出是否会变成别的命令的参数或脚本。
// 返回：echo / printf 的参数与 argSpecs、gitArgSpecs 登记的文字去掉，其余原样保留；没登记的命令全部保留。
// consumed 时 echo、printf、git ls-files 打印出来的就是文件名或命令，grep 一类的模式决定筛出哪些文件名，都照查；
// 反向筛选（-v）的模式是要排除的，仍只当文字。
func fileOperands(name string, args []string, consumed bool) []string {
	spec, ok := argSpecs[name]
	if consumed && isSearch(name) && !spec.inverted(args) {
		return args
	}
	switch name {
	case "echo", "printf":
		if consumed {
			return splitNames(args)
		}
		return nil
	case "git":
		sub, rest, _ := splitGitGlobal(args)
		if spec, ok = gitArgSpecs[sub]; !ok || consumed && (sub == "ls-files" || isSearch(sub)) {
			return args
		}
		_, words := spec.split(rest)
		return slices.Concat(args[:len(args)-len(rest)], words)
	}
	if !ok {
		return args
	}
	_, words := spec.split(args)
	return words
}

// isSearch 判断命令或 git 子命令 name 是否按模式筛选文字：它的模式就是筛出来的文件名。
func isSearch(name string) bool {
	switch name {
	case "grep", "egrep", "fgrep", "rg":
		return true
	}
	return false
}

// splitNames 把要打印或喂给命令的文字拆成单个的词，引号、分隔符与 printf 的 \n、\t、\0 都算间隔。
func splitNames(texts []string) []string {
	joined := strings.NewReplacer(`\n`, " ", `\t`, " ", `\0`, " ").Replace(strings.Join(texts, " "))
	return strings.FieldsFunc(joined, func(r rune) bool { return strings.ContainsRune(" \t\r\n\"'`;|&<>()", r) })
}

// runsInput 判断一段命令是否把标准输入当成参数、脚本或文件名清单：xargs、不带脚本的 shell、read 循环、tar 与 zip。
func runsInput(words []string) bool {
	cmd := commandTokens(words)
	for _, w := range words[:len(words)-len(cmd)] {
		if filepath.Base(w) == "xargs" {
			return true
		}
	}
	return len(cmd) > 0 && (isShellName(cmd[0]) || cmd[0] == "read" || packsListed(cmd))
}

// tarSpec 登记 tar 带取值的短选项，用来分清 -T - 与 -f -、-X -：后两个的短横线不是文件名清单。
var tarSpec = argSpec{next: "bCfFgHIKLNTVX", longNext: map[string]int{"--files-from": 1}}

// packsListed 判断打包命令是否从标准输入读文件名清单：tar 的 -T -、--files-from=-，zip 的 -@、--names-stdin。
// 输入 cmd：commandTokens 的结果，非空。
func packsListed(cmd []string) bool {
	switch filepath.Base(cmd[0]) {
	case "tar", "gtar", "bsdtar":
		return has(tarSpec.values(cmd[1:], "-T", "--files-from"), "-")
	case "zip":
		return slices.ContainsFunc(cmd[1:], func(a string) bool {
			// 这几个字母的取值可以粘连，里面的 @ 不是选项，如 -x@清单文件
			return a == "--names-stdin" || strings.Contains(shortFlags(a, "binPtx"), "@")
		})
	}
	return false
}

// markConsumed 给每一段标上输出是否会变成别的命令的参数或脚本：在命令替换里，或沿管道往后会进 xargs、shell、read。
// 后面任何一层括号、花括号或循环的结尾接了这样的管道也算，不核对这一段是否真在里面，宁可多查。
func markConsumed(segs []segment) {
	feeds, groupFeeds := false, false // 当前段、后面某个组的结尾，输出是否会进到这样的命令
	for i := len(segs) - 1; i >= 0; i-- {
		s := &segs[i]
		feeds = s.piped && i+1 < len(segs) && (feeds || runsInput(segs[i+1].words))
		groupFeeds = groupFeeds || feeds && s.closesGroup()
		s.consumed = feeds || groupFeeds
	}
	substs := []bool{false} // 由外到内各层括号里是否处在命令替换中，首项是最外层
	for i := range segs {
		s := &segs[i]
		inSubst := substs[len(substs)-1]
		s.consumed = s.consumed || inSubst
		switch {
		case s.is("("):
			substs = append(substs, inSubst || s.subst)
		case s.is(")") && len(substs) > 1:
			substs = substs[:len(substs)-1]
		}
	}
}

// namesSecret 判断命令 name 的一个参数是否指向凭据文件。
func namesSecret(name, t string) bool {
	return slices.ContainsFunc(pathCandidates(name, t), isSecretPath)
}

// pathCandidates 列出一个参数里可能是文件路径的部分。
// 除了参数本身，还有：引号参数里重定向与 heredoc 的写入目标、@ 后面的上传文件（-d @.env、-F f=@.env;type=x）、
// 选项或 dd 用等号给的取值（--env-file=.env、if=.env）、短选项粘连的取值（-F.env）。
func pathCandidates(name, t string) []string {
	if excludeOptRe.MatchString(t) {
		return nil
	}
	parts := []string{t, redirectRe.ReplaceAllString(t, ""), nestedHeredocRe.FindString(t)}
	if i := strings.LastIndex(t, "@"); i >= 0 {
		file, _, _ := strings.Cut(t[i+1:], ";")
		parts = append(parts, file)
	}
	if _, value, ok := strings.Cut(t, "="); ok && (name == "dd" || strings.HasPrefix(t, "-")) {
		parts = append(parts, value)
	}
	// 粘连的取值前面可能有好几个开关字母（-aF.env、-aFid_rsa）：前者去掉全部字母，后者从 id_ 处截取
	glued := shortFlags(t, "")
	return append(parts,
		strings.TrimLeft(glued, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"),
		glued[max(strings.Index(glued, "id_"), 0):])
}

// isShellName 判断命令（可带路径）是否是会用 -c 接收脚本的 shell。
func isShellName(cmd string) bool {
	switch filepath.Base(cmd) {
	case "sh", "bash", "zsh":
		return true
	}
	return false
}

// scriptArgs 取 shell 命令行里全部可能的脚本参数，即每个含 c 的短选项后面的一项。
// 取全部而不是第一个：bash 也接受 -norc 这样的单横线长选项，只看第一个会漏掉真正的 -c。
func scriptArgs(args []string) []string {
	var scripts []string
	for i, a := range args {
		if scriptFlagRe.MatchString(a) && i+1 < len(args) {
			scripts = append(scripts, args[i+1])
		}
	}
	return scripts
}

// stripPrefixes 去掉 VAR=x、env、sudo、command、time 等前缀，露出真正的命令名。
func stripPrefixes(tokens []string) []string {
	for len(tokens) > 0 {
		t := tokens[0]
		switch {
		case t == "env" || t == "sudo" || t == "command" || t == "time" || t == "nohup" || t == "exec":
			tokens = tokens[1:]
		case isAssignment(t):
			tokens = tokens[1:]
		default:
			return tokens
		}
	}
	return tokens
}

// isAssignment 判断一个词是否是命令前的环境变量赋值（VAR=x）。
func isAssignment(t string) bool {
	return strings.Contains(t, "=") && !strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "=")
}

// shellKeywords 是后面直接跟着一条命令的 shell 关键字。
var shellKeywords = map[string]bool{
	"do": true, "then": true, "else": true, "elif": true, "if": true, "while": true, "until": true, "{": true, "!": true,
}

// wrapperSpec 描述一个「替别的命令做前缀」的命令，据此跳过它自己的参数，找到真正执行的命令。
type wrapperSpec struct {
	short       string   // 带取值的短选项字母；写成 -u root 时取值是下一个词，写成 -uroot 时不是
	long        []string // 带取值的长选项；写成 --user root 时取值是下一个词
	positionals int      // 选项之后、命令之前的固定参数个数，如 timeout 的时长
}

var wrapperSpecs = map[string]wrapperSpec{
	"command": {},
	"nohup":   {},
	"exec":    {short: "a"},
	"time":    {short: "fo", long: []string{"--format", "--output"}},
	"env":     {short: "uC", long: []string{"--unset", "--chdir"}},
	"nice":    {short: "n", long: []string{"--adjustment"}},
	"timeout": {short: "ks", long: []string{"--kill-after", "--signal"}, positionals: 1},
	"sudo": {short: "CDghpRrTtUu", long: []string{
		"--close-from", "--chdir", "--group", "--host", "--prompt", "--chroot",
		"--role", "--command-timeout", "--type", "--other-user", "--user",
	}},
	// J、R、S 是 macOS xargs 的带取值选项，GNU xargs 没有同名选项，不冲突
	"xargs": {short: "adEIJLnPRSs", long: []string{
		"--arg-file", "--delimiter", "--max-args", "--max-chars", "--max-procs", "--process-slot-var",
	}},
}

// commandTokens 去掉一段命令前面的控制关键字、环境变量赋值与前缀命令（连同其选项和取值），露出真正执行的命令。
// 开头的命令替换占位也去掉：它可能展开成空或前缀命令，如 $(true) git push，后面的词照查。
// 返回：首项是命令名，其余是它的参数；只有前缀没有命令时为空。
// 例：`then sudo -u root timeout 60 git push` → [git push]。
func commandTokens(tokens []string) []string {
	for len(tokens) > 0 {
		t := tokens[0]
		spec, isWrapper := wrapperSpecs[filepath.Base(t)]
		switch {
		case isWrapper:
			tokens = spec.skipArgs(tokens[1:])
		case shellKeywords[t] || isAssignment(t) || t == substPlaceholder || t == markerPlaceholder:
			tokens = tokens[1:]
		default:
			return tokens
		}
	}
	return tokens
}

// skipArgs 跳过前缀命令自己的选项、取值与固定参数，返回剩下的词；-- 之后不再有选项。
func (w wrapperSpec) skipArgs(args []string) []string {
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		opt := args[i]
		i++
		if opt == "--" {
			break
		}
		if w.valueFollows(opt) {
			i++
		}
	}
	return args[min(i+w.positionals, len(args)):]
}

// valueFollows 判断选项的取值是否是下一个词。
// 短选项组合里第一个带取值的字母若不在末尾，其后的字符就是取值（-n10），不占下一个词。
func (w wrapperSpec) valueFollows(opt string) bool {
	if strings.HasPrefix(opt, "--") {
		return has(w.long, opt)
	}
	return strings.IndexAny(opt, w.short) == len(opt)-1
}

// evalGit 裁决 git 子命令。args 不含开头的 "git"；dirs 是执行它时的目录状态，用来找提交说明文件。
func evalGit(args []string, dirs workDirs) verdict {
	sub, rest, v := splitGitGlobal(args)
	if v.Decision != allow || sub == "" {
		return v
	}
	rest = expandOptions(sub, rest)
	if has(rest, "--no-verify") {
		return denyf("禁止 --no-verify 绕过 git 钩子（AGENTS.md「AI 代理硬性纪律」）")
	}
	gitDirs, _ := dirs.underGit(args)
	switch sub {
	case "commit":
		return evalCommit(rest, gitDirs)
	case "merge":
		return evalMessage(sub, rest, gitDirs)
	case "push":
		return evalPush(rest)
	case "tag":
		return evalTag(rest)
	default:
		return evalGitDestructive(sub, rest)
	}
}

// gitAbbrevs 按子命令登记要拦的长选项的最短缩写：git 接受长选项的任何无歧义前缀。
// 取值是在 git 2.43 上逐个试出来的，再短一个字符 git 就报有歧义；没有登记的长选项只认全名，如 merge 的 --no-verify。
var gitAbbrevs = map[string]map[string]string{
	"commit": {"--no-veri": "--no-verify", "--fil": "--file", "--tr": "--trailer"},
	"push": {
		"--no-veri": "--no-verify", "--force-w": "--force-with-lease", "--force-i": "--force-if-includes",
		"--m": "--mirror", "--de": "--delete", "--pru": "--prune", "--ta": "--tags", "--fol": "--follow-tags",
	},
	"merge":  {"--fi": "--file", "--m": "--message"},
	"rebase": {"--no-veri": "--no-verify"},
	"am":     {"--no-v": "--no-verify"},
	"tag":    {"--d": "--delete", "--forc": "--force"},
	"reset":  {"--h": "--hard"},
	"clean":  {"--f": "--force"},
	// --file 与 --type 本身不拦，但认不出缩写就会把取值当成键名
	"config": {
		"--unset-": "--unset-all", "--rem": "--remove-section", "--ren": "--rename-section",
		"--fil": "--file", "--t": "--type",
	},
}

// expandOptions 把 git 子命令 sub 的参数里登记过的长选项缩写还原成全名，等号后面的取值不动，后面的规则只需认全名。
// 例：("push", [--force-w=x origin]) → [--force-with-lease=x origin]。
func expandOptions(sub string, args []string) []string {
	out := slices.Clone(args)
	for i, a := range out {
		name, _, _ := strings.Cut(a, "=")
		for shortest, full := range gitAbbrevs[sub] {
			if strings.HasPrefix(name, shortest) && strings.HasPrefix(full, name) {
				out[i] = full + a[len(name):]
			}
		}
	}
	return out
}

// gitGlobalValueOpts 是取值写成下一个词的 git 全局选项；漏掉任何一个，它的取值就会被当成子命令。
var gitGlobalValueOpts = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true,
	"--namespace": true, "--super-prefix": true, "--config-env": true, "--attr-source": true,
}

// splitGitGlobal 跳过 git 的全局选项（-C dir、-c k=v、--no-pager…），返回子命令与其参数。
// 输入 args：不含开头的 "git"。
// 返回：子命令为空表示只有全局选项；临时改写 core.hooksPath 的直接拒绝，见 overridesHooksPath。
// 不解析 -C 的目标目录：现有 git 规则在任何仓库都一律生效，目录只影响要不要查，由 workDirs.ownsGit 判断。
// 例：`-C push status` → ("status", nil)，-C 的取值不会被当成子命令。
func splitGitGlobal(args []string) (sub string, rest []string, v verdict) {
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		if overridesHooksPath(args[i:]) {
			return "", nil, denyf("不得临时改写 core.hooksPath 绕过 git 钩子")
		}
		if gitGlobalValueOpts[args[i]] && i+1 < len(args) {
			i += 2
			continue
		}
		i++
	}
	if i >= len(args) {
		return "", nil, allowVerdict
	}
	return args[i], args[i+1:], allowVerdict
}

// overridesHooksPath 判断 args 开头的全局选项是否临时改写 core.hooksPath。
// 输入 args：非空，首项以短横线开头。返回：-c 键=值、--config-env 键=变量名（空格或等号写法）指向该键时为 true。
func overridesHooksPath(args []string) bool {
	setting, ok := strings.CutPrefix(args[0], "--config-env=")
	if !ok && len(args) > 1 && (args[0] == "-c" || args[0] == "--config-env") {
		setting, ok = args[1], true
	}
	return ok && strings.HasPrefix(strings.ToLower(setting), "core.hookspath")
}

// evalGitDestructive 拦会丢弃本地改动或卸载钩子的子命令：reset --hard、clean -f、config core.hooksPath。
func evalGitDestructive(sub string, rest []string) verdict {
	switch sub {
	case "reset":
		if has(rest, "--hard") {
			return denyf("禁止 git reset --hard（会丢弃未提交改动）；需要时请用户亲自执行")
		}
	case "clean":
		for _, a := range rest {
			if a == "--force" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "f")) {
				return denyf("禁止 git clean -f（会删除未跟踪文件）；需要时请用户亲自执行")
			}
		}
	case "config":
		if gitConfigWritesHooksPath(rest) {
			return denyf("不得修改 core.hooksPath（会卸载 git 钩子）；安装请用 make hooks")
		}
	}
	return allowVerdict
}

// gitConfigValueOpts 是 git config 里带独立取值参数的选项（取值不算位置参数）。
var gitConfigValueOpts = map[string]bool{
	"-f": true, "--file": true, "--blob": true, "--type": true, "--default": true, "--comment": true, "--value": true,
}

// gitConfigWriteOpts / gitConfigWriteSubs 是 git config 的写入类选项与子命令（git 2.46+ 子命令形式）。
var (
	gitConfigWriteOpts = map[string]bool{
		"--unset": true, "--unset-all": true, "--add": true, "--replace-all": true,
		"--rename-section": true, "--remove-section": true, "--edit": true, "-e": true,
	}
	gitConfigWriteSubs = map[string]bool{
		"set": true, "unset": true, "rename-section": true, "remove-section": true, "edit": true,
	}
	gitConfigReadOpts = map[string]bool{
		"--get": true, "--get-all": true, "--get-regexp": true, "--get-urlmatch": true,
	}
)

// gitConfigWritesHooksPath 判断一次 git config 调用是否会改写 core.hooksPath。
// 输入 rest：config 之后的参数。
// 返回：写 / 删 core.hooksPath、删改 core 整节 → true；只读（--get 系、get 子命令、单键无值）或不涉及该键 → false。
// 读写分不清时按写处理（宁可多拦）。
// 例：`--get core.hooksPath` → false；`core.hooksPath x` → true；`--remove-section core` → true。
func gitConfigWritesHooksPath(rest []string) bool {
	var positional []string
	write, read := false, false
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case gitConfigValueOpts[a]:
			i++ // 跳过选项取值
		case gitConfigWriteOpts[a]:
			write = true
		case gitConfigReadOpts[a]:
			read = true
		case strings.HasPrefix(a, "-"):
			// --local / --global / --type=bool 等不影响读写判定
		default:
			positional = append(positional, a)
		}
	}
	if len(positional) > 0 {
		switch sub := strings.ToLower(positional[0]); {
		case gitConfigWriteSubs[sub]:
			write, positional = true, positional[1:]
		case sub == "get":
			read, positional = true, positional[1:]
		}
	}
	for _, p := range positional {
		if strings.EqualFold(p, "core") && write {
			return true // 删 / 改 core 整节会连带 hooksPath
		}
	}
	if len(positional) == 0 || !strings.EqualFold(positional[0], "core.hooksPath") {
		return false
	}
	if write {
		return true
	}
	// 只读：显式 --get 系（其后可跟值正则）或单键无值；「键 值」两个位置参数就是写入
	return !read && len(positional) > 1
}

// shortFlags 取短选项组合里的开关字母，如 -uf 得到 uf；不是短选项时为空。
// 输入 a：一个参数；valued：带取值的选项字母，遇到就停，因为它后面粘连的字符是取值，不是开关。
// 例：("-nm", "m") → "n"；("-uno", "u") → ""。
func shortFlags(a, valued string) string {
	if !strings.HasPrefix(a, "-") || strings.HasPrefix(a, "--") {
		return ""
	}
	if i := strings.IndexAny(a, valued); i > 0 {
		return a[1:i]
	}
	return a[1:]
}

// argSpec 登记一个命令的参数写法，用来分清开关、选项取值、文字与文件。
type argSpec struct {
	next     string         // 带取值的短选项字母，取值可以粘连，也可以是下一个词，如 -mx 与 -m x
	glued    string         // 取值只能粘连的短选项字母，单独写时没有取值，如 -uno 与 -u
	bare     string         // 不带取值的短选项字母，texts 不为 0 时才用到
	longNext map[string]int // 长选项占用后面几个词作取值
	longBare []string       // 不带取值的长选项，texts 不为 0 时才用到
	textOpts []string       // 取值是文字的选项，如 -m、--message
	texts    int            // 开头几个非选项词是文字，如 grep 的模式、jq 的过滤器
	sources  []string       // 文字改由这些选项给出，出现任何一个，非选项词就全是文件，如 grep 的 -e
}

// allTexts 作 argSpec.texts 的取值，表示非选项词全是文字。
const allTexts = 1 << 30

// searchLongBare 是 grep、git grep 与 rg 常用的不带取值的长选项。
var searchLongBare = []string{
	"--basic-regexp", "--cached", "--count", "--extended-regexp", "--files-with-matches", "--files-without-match",
	"--fixed-strings", "--heading", "--hidden", "--ignore-case", "--invert-match", "--line-number", "--line-regexp",
	"--multiline", "--no-filename", "--no-heading", "--no-ignore", "--no-index", "--no-messages", "--only-matching",
	"--pcre2", "--perl-regexp", "--quiet", "--recursive", "--smart-case", "--untracked", "--with-filename",
	"--word-regexp",
}

// grepSpec 供 grep、egrep、fgrep 与 git grep 共用。
var grepSpec = argSpec{
	next: "ABCDdefm", glued: "O", bare: "EFGHILPRTUWZabchilnopqrsuvwxyz0123456789", longBare: searchLongBare,
	textOpts: []string{"-e", "--regexp"}, texts: 1, sources: []string{"-e", "-f", "--regexp", "--file"},
}

// argSpecs 登记参数里带文字的命令；没登记的选项按可能带取值处理，后面的非选项词照查。
var argSpecs = map[string]argSpec{
	"grep": grepSpec, "egrep": grepSpec, "fgrep": grepSpec,
	"rg": {
		next: "ABCEMTdefgjmrt", bare: "0FHILNPSUacilnopqsuvwxz", longBare: searchLongBare,
		textOpts: []string{"-e", "--regexp"}, texts: 1,
		sources: []string{"-e", "-f", "--regexp", "--file", "--files", "--type-list"},
	},
	"jq": {
		next: "Lf", bare: "CMRSacehjnrsV",
		longNext: map[string]int{"--arg": 2, "--argjson": 2, "--slurpfile": 2, "--rawfile": 2, "--indent": 1},
		longBare: []string{
			"--args", "--compact-output", "--exit-status", "--join-output", "--jsonargs", "--null-input",
			"--raw-input", "--raw-output", "--slurp", "--sort-keys", "--stream", "--tab",
		},
		texts: 1, sources: []string{"-f", "--from-file"},
	},
	"gh": {textOpts: []string{"-q", "--jq"}},
}

// gitArgSpecs 登记 git 子命令；commit 与 tag 漏掉带取值的字母，粘连的取值就会被当成开关。
var gitArgSpecs = map[string]argSpec{
	"commit": {next: "mFCct", glued: "uS", longNext: map[string]int{"--file": 1}, textOpts: []string{"-m", "--message"}},
	"merge":  {next: "mFsX", glued: "S", longNext: map[string]int{"--file": 1}, textOpts: []string{"-m", "--message"}},
	"tag": {
		next: "mFu", glued: "n", longNext: map[string]int{"--sort": 1}, textOpts: []string{"-m", "--message"},
	},
	"log":  {next: "GSLn", textOpts: []string{"-G", "-S", "--author", "--committer", "--grep"}},
	"grep": grepSpec,
	// ls-files 只打印文件名，不读内容
	"ls-files": {
		next: "Xx", bare: "cdfikmorstuvz",
		longNext: map[string]int{"--exclude-from": 1, "--exclude-per-directory": 1, "--with-tree": 1},
		longBare: []string{
			"--cached", "--deleted", "--directory", "--error-unmatch", "--exclude-standard", "--full-name",
			"--ignored", "--modified", "--others", "--stage", "--unmerged",
		},
		textOpts: []string{"-x", "--exclude"}, texts: allTexts,
	},
}

// option 是一个选项词的解析结果。
type option struct {
	flags  string // 短开关字母，取值里的字母不算
	name   string // 长选项名，或带取值的短选项，如 --message、-m；只有开关时为空
	inline string // 粘连或用等号给出的取值
	values int    // 占用后面几个词作取值，已经粘连或用等号给出时为 0
	known  bool   // 是否登记过；没登记的不知道占不占用后面的词
}

// parse 解析一个以短横线开头的词。
func (s argSpec) parse(a string) option {
	if strings.HasPrefix(a, "--") || has(s.textOpts, a) {
		name, value, inline := strings.Cut(a, "=")
		values := s.longNext[name]
		if has(s.textOpts, name) {
			values = 1
		}
		known := inline || values > 0 || has(s.longBare, name)
		if inline {
			values = 0
		}
		return option{name: name, inline: value, values: values, known: known}
	}
	flags := shortFlags(a, s.next+s.glued)
	o := option{flags: flags, known: strings.Trim(flags, s.bare) == ""}
	if valued := a[1+len(flags):]; valued != "" {
		o.name, o.inline = "-"+valued[:1], valued[1:]
		if strings.Contains(s.next, valued) && len(valued) == 1 {
			o.values = 1
		}
	}
	return o
}

// values 取选项 names 的全部取值，粘连、等号与写成下一个词三种写法都认；-- 之后不再有选项。
// 例：commit 的 ([-aF msg.txt], "-F", "--file") → [msg.txt]。
func (s argSpec) values(args []string, names ...string) []string {
	var out []string
	for i := 0; i < len(args) && args[i] != "--"; i++ {
		if args[i] == "-" || !strings.HasPrefix(args[i], "-") {
			continue
		}
		o := s.parse(args[i])
		following := args[i+1 : min(i+1+o.values, len(args))]
		i += len(following)
		switch {
		case !has(names, o.name):
		case o.values > 0:
			out = append(out, following...)
		default:
			out = append(out, o.inline)
		}
	}
	return out
}

// inverted 判断搜索命令的参数是否要求反向筛选，即带 -v 或 --invert-match；-- 之后不再有选项。
func (s argSpec) inverted(args []string) bool {
	flags, _ := s.split(args)
	return strings.Contains(flags, "v") || has(args, "--invert-match")
}

// split 按登记的写法拆开参数。
// 输入 args：命令名（git 是子命令名）之后的参数。
// 返回：flags 是出现过的全部短开关字母；words 是去掉文字之后剩下的词，供查凭据文件。
// -- 之后不再有选项。前面出现没登记的选项时，分不清哪个词是文字，非选项词全部保留。
func (s argSpec) split(args []string) (flags string, words []string) {
	var texts []int // words 里可能是文字的下标，看完全部选项才能确定
	certain, optsEnded := true, false
	for i := 0; i < len(args); {
		a := args[i]
		if optsEnded || a == "-" || !strings.HasPrefix(a, "-") {
			if len(texts) < s.texts {
				texts = append(texts, len(words))
			}
			words = append(words, a)
			i++
			continue
		}
		o := s.parse(a)
		optsEnded = a == "--"
		flags += o.flags
		if has(s.sources, o.name) || !optsEnded && !o.known && len(texts) < s.texts {
			certain = false
		}
		end := min(i+1+o.values, len(args))
		if !has(s.textOpts, o.name) {
			words = append(words, args[i:end]...)
		}
		i = end
	}
	if !certain {
		return flags, words
	}
	for _, at := range slices.Backward(texts) {
		words = slices.Delete(words, at, at+1)
	}
	return flags, words
}

// evalCommit 只拦绕过钩子与自写豁免；在 main 上直接提交是允许的（改代码走 worktree，见 AGENTS.md）。
// 输入 dirs：git 切换目录（-C）之后的状态，说明文件的相对路径以它为基准。
func evalCommit(args []string, dirs workDirs) verdict {
	if flags, _ := gitArgSpecs["commit"].split(args); strings.Contains(flags, "n") {
		return denyf("git commit -n 等同 --no-verify，禁止绕过 git 钩子")
	}
	return evalMessage("commit", args, dirs)
}

// evalMessage 拒绝在 git commit、git merge 的说明里自写治理豁免：两者的说明都会进提交历史，治理守卫同样认。
// 输入 sub：子命令名，须在 gitArgSpecs 里登记；args、dirs：同 evalCommit。
func evalMessage(sub string, args []string, dirs workDirs) verdict {
	texts, v := messageTexts(sub, args, dirs)
	if v.Decision != allow {
		return v
	}
	if slices.ContainsFunc(slices.Concat(args, texts), writesOverride) {
		return denyf("「治理豁免」只能由人写进提交说明，agent 不得自行豁免治理守卫")
	}
	return allowVerdict
}

// messageTexts 读出 git commit、git merge 的 -F、--file 指向的说明文件，内容与 -m 的说明按同一条规则检查。
// 返回：能读到的各份内容；文件其实是指向凭据文件的链接时拒绝。
// -F - 与此刻读不到的文件判断不了，按 evalShell 的约定放行：同一条命令里写出来的说明，evalSegments 已对整条文本查过。
func messageTexts(sub string, args []string, dirs workDirs) ([]string, verdict) {
	var texts []string
	for _, name := range gitArgSpecs[sub].values(args, "-F", "--file") {
		if name == "-" || dirs.unknown && isRelative(name) {
			continue
		}
		target, err := filepath.EvalSymlinks(resolvePath(name, dirs.current))
		if err != nil {
			continue
		}
		if isSecretPath(target) {
			return nil, denySecret(name)
		}
		repo, _ := repoRoot(dirs.current) // 出错时 repo 为空，只剩临时目录可读
		if text, ok := readMessage(target, repo); ok {
			texts = append(texts, text)
		}
	}
	return texts, allowVerdict
}

// readMessage 读说明文件 p 开头至多 maxMessageBytes 字节。
// 输入 p：解析过链接的绝对路径，调用方已排除凭据文件；repo：git 命令所在仓库的根，可空。
// 返回：不许读、不是普通文件（管道会一直等到有人写）或读取出错时 ok 为 false。
func readMessage(p, repo string) (text string, ok bool) {
	if !mayReadMessage(p, repo) {
		return "", false
	}
	if info, err := os.Stat(p); err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	f, err := os.Open(p)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxMessageBytes))
	return string(b), err == nil
}

// mayReadMessage 判断说明文件 p 的位置能不能读：只读仓库与系统临时目录里的。
// 其余位置（如 HOME 下）的凭据未必能从文件名看出来，一律不读。
func mayReadMessage(p, repo string) bool {
	return within(p, repo) || isTempPath(p)
}

// writesOverride 判断 git commit、git merge 的一个参数或说明文件的内容是否会在说明里写出有效的治理豁免；只是提到这四个字的不算。
func writesOverride(a string) bool {
	return govOverrideRe.MatchString(a) || trailerOverrideRe.MatchString(a)
}

// evalPush 拒绝强推、删除远端引用与推送 tag。
func evalPush(args []string) verdict {
	for _, a := range args {
		switch {
		case a == "--force" || a == "-f" || strings.HasPrefix(a, "--force-with-lease") || a == "--force-if-includes" || a == "--mirror":
			return denyf("禁止强推（" + a + "）；改写远端历史须用户亲自执行")
		case a == "--delete" || a == "-d" || a == "--prune":
			return denyf("禁止删除远端引用（" + a + "）；须用户亲自执行")
		case a == "--tags" || a == "--follow-tags":
			return denyf("AI 代理不得推送 tag（发布由人执行，见 docs/RELEASE.md）")
		case strings.Contains(shortFlags(a, "o"), "f"):
			return denyf("禁止强推（" + a + "）；改写远端历史须用户亲自执行")
		case strings.Contains(shortFlags(a, "o"), "d"):
			return denyf("禁止删除远端引用（" + a + "）；须用户亲自执行")
		case strings.HasPrefix(a, "-"):
		case strings.HasPrefix(a, "+"):
			return denyf("禁止强推 refspec（" + a + "）")
		case strings.HasPrefix(a, ":"):
			return denyf("禁止删除远端引用（" + a + "）")
		case isTagRef(refDst(a)):
			return denyf("AI 代理不得推送 tag（" + a + "），发布由人执行，见 docs/RELEASE.md")
		}
	}
	return allowVerdict
}

// isTagRef 判断推送的目标端是否是 tag；写明 refs/heads/ 的是分支，名字像版本号也不算。
func isTagRef(ref string) bool {
	return !strings.HasPrefix(ref, "refs/heads/") && tagRefRe.MatchString(ref)
}

// refDst 取 refspec 的目标端：src:dst → dst；无冒号时即本身。
func refDst(refspec string) string {
	if i := strings.LastIndex(refspec, ":"); i >= 0 {
		return refspec[i+1:]
	}
	return refspec
}

// evalTag 放行列出与创建 tag；删除（-d / --delete）与移动（-f / --force）一律拒绝。
// 推送 tag 属于发布，由 evalPush 拦截。
func evalTag(args []string) verdict {
	flags, _ := gitArgSpecs["tag"].split(args)
	if has(args, "--delete") || has(args, "--force") || strings.ContainsAny(flags, "df") {
		return denyf("AI 代理不得删除 / 移动 tag（已推送的 tag 不可改，见 docs/RELEASE.md）")
	}
	return allowVerdict
}

// dirTracker 按段推进目录状态。圆括号（子 shell 与命令替换）里的 cd 不影响括号外面，所以进括号时记下状态、出括号时恢复。
type dirTracker struct {
	dirs  workDirs
	outer []workDirs // 各层括号外面的目录状态，由外到内
}

// advance 处理完一段命令后更新目录状态。
// 输入 words：splitSegments 切出的一段的词；单独一个括号表示子 shell 的开始或结束，没有配对的右括号不起作用。
func (t *dirTracker) advance(words []string) {
	switch {
	case slices.Equal(words, []string{"("}):
		t.outer = append(t.outer, t.dirs)
	case slices.Equal(words, []string{")"}):
		if n := len(t.outer); n > 0 {
			t.dirs, t.outer = t.outer[n-1], t.outer[:n-1]
		}
	default:
		t.dirs = t.dirs.after(commandTokens(words))
	}
}

// workDirs 是逐段裁决时的目录状态，供递归删除解析相对路径、判断 git 命令落在哪个仓库。
// cd 可能失败，所以保留起始目录，递归删除两处都要判。
type workDirs struct {
	origin  string    // 整条命令开始时的目录
	current string    // 执行完前面各段 cd、pushd、popd 之后的目录
	unknown bool      // 前面有解析不了的目录切换，current 不可信
	pushed  *workDirs // 最近一次 pushd 之前的状态，popd 时恢复；nil 表示目录栈是空的或已经不可信
}

// after 返回执行完一段命令之后的目录状态。
// 输入 tokens：commandTokens 的结果；不是 cd、pushd、popd 时状态不变。
// cd 与 pushd 只认单个目录参数，popd 只认不带参数；其余写法（如 pushd +1）都算解析不了。
func (d workDirs) after(tokens []string) workDirs {
	if len(tokens) == 0 {
		return d
	}
	targets := tokens[1:]
	switch tokens[0] {
	case "cd":
		if len(targets) != 1 {
			d.unknown = true
			return d
		}
		return d.enter(targets[0])
	case "pushd":
		if len(targets) != 1 || strings.HasPrefix(targets[0], "+") || strings.HasPrefix(targets[0], "-") {
			return d.lostStack()
		}
		next := d.enter(targets[0])
		next.pushed = &d
		return next
	case "popd":
		if d.pushed == nil || len(targets) > 0 {
			return d.lostStack()
		}
		return *d.pushed
	}
	return d
}

// enter 返回切换到 target 之后的状态，cd、pushd 与 git -C 共用。
// 目标含变量或通配符、cd - 与 ~user 都算解析不了，之后要再切换到绝对路径才恢复可信。
func (d workDirs) enter(target string) workDirs {
	if !isPlainDir(target) {
		d.unknown = true
		return d
	}
	d.current = resolvePath(target, d.current)
	d.unknown = d.unknown && isRelative(target)
	return d
}

// lostStack 返回目录栈也不可信的状态：轮转、交换或弹出了看不见的一层，之后的 popd 同样解析不了。
func (d workDirs) lostStack() workDirs {
	d.unknown = true
	d.pushed = nil
	return d
}

// ownsGit 判断一条 git 命令是否归守卫管。
// 输入 args：不含开头的 git；root：起始目录所在的仓库根，空串表示起始目录不在仓库里。
// 返回：起始目录在仓库里时，切到哪里都管；不在时看 cd、pushd 与 -C 切换后的目录是否在仓库里，
// 解析不了或用 --git-dir、--work-tree 另外指定的，按在仓库里处理。
func (d workDirs) ownsGit(args []string, root string) bool {
	if root != "" {
		return true
	}
	d, elsewhere := d.underGit(args)
	return elsewhere || d.unknown || mayBeRepo(d.current)
}

// underGit 返回 git 按全局选项 -C 切换目录之后的状态。
// 输入 args：不含开头的 git。返回：elsewhere 表示用 --git-dir 或 --work-tree 另外指定了仓库。
func (d workDirs) underGit(args []string) (dirs workDirs, elsewhere bool) {
	for i := 0; i < len(args) && strings.HasPrefix(args[i], "-"); i++ {
		opt, _, _ := strings.Cut(args[i], "=")
		elsewhere = elsewhere || opt == "--git-dir" || opt == "--work-tree"
		if opt == "-C" && i+1 < len(args) {
			d = d.enter(args[i+1])
		}
		if gitGlobalValueOpts[args[i]] {
			i++
		}
	}
	return d, elsewhere
}

// isPlainDir 判断切换目录的目标能否只凭文本得出目录：不含变量、命令替换与通配符，也不是选项、cd - 或 ~user。
func isPlainDir(p string) bool {
	if strings.ContainsAny(p, "$`*?[{") || strings.HasPrefix(p, "-") {
		return false
	}
	return !strings.HasPrefix(p, "~") || !isRelative(p)
}

// isRelative 判断 p 是否是以当前目录为基准的相对路径。
// 以变量或命令替换开头的不算：展开之前看不出是不是绝对路径，如 rm -rf "$tmp"。
func isRelative(p string) bool {
	if filepath.IsAbs(p) || p == "~" || strings.HasPrefix(p, "~/") {
		return false
	}
	return !strings.HasPrefix(p, "$") && !strings.HasPrefix(p, "`")
}

// evalRm 拒绝递归删除仓库外、仓库根本身、.git 内（含嵌套仓库的 .git）的路径，以及在仓库根用通配符整片删除。
// 相对路径按起始目录与切换之后的目录各判一次，任一处不允许就拒绝；切换的目标解析不了时一律拒绝。
func evalRm(args []string, dirs workDirs, root string) verdict {
	recursive := false
	var targets []string
	for _, a := range args {
		switch {
		case isRecursiveFlag(a):
			recursive = true
		case strings.HasPrefix(a, "-"):
		default:
			targets = append(targets, a)
		}
	}
	if !recursive {
		return allowVerdict
	}
	for _, t := range targets {
		if v := evalRmTarget(t, dirs.origin, root); v.Decision != allow {
			return v
		}
		if !isRelative(t) {
			continue
		}
		if dirs.unknown {
			return denyf("前面切换目录的目标无法解析，禁止再递归删除相对路径（" + t + "）；请改用绝对路径")
		}
		if v := evalRmTarget(t, dirs.current, root); v.Decision != allow {
			return v
		}
	}
	return allowVerdict
}

// isRecursiveFlag 判断 rm 的一个参数是否要求递归：含 r、R 的短选项组合，或 --recursive 及其缩写（rm 只有它以 --r 开头）。
func isRecursiveFlag(a string) bool {
	if strings.HasPrefix(a, "--") {
		return len(a) > len("--") && strings.HasPrefix("--recursive", a)
	}
	return strings.HasPrefix(a, "-") && strings.ContainsAny(a, "rR")
}

// evalRmTarget 裁决递归删除的一个目标 t，相对路径以 cwd 为基准。
func evalRmTarget(t, cwd, root string) verdict {
	p := resolvePath(t, cwd)
	dir := p
	if strings.ContainsAny(filepath.Base(p), "*?[") {
		dir = filepath.Dir(p)
		if dir == root {
			return denyf("禁止在仓库根用通配符递归删除（" + t + "）")
		}
	}
	rel, _ := filepath.Rel(root, dir)
	switch {
	case dir == root:
		return denyf("禁止递归删除仓库根（" + t + "）")
	case within(dir, root) && insideGitDir(rel):
		return denyf("禁止删除 .git 内容（" + t + "）")
	case within(dir, root) || isTempPath(dir):
		return allowVerdict
	default:
		return denyf("禁止递归删除仓库外路径（" + t + "）")
	}
}

// isTempPath 判断 p 是否在系统临时目录下（agent 的草稿区），这类路径允许递归删除。
func isTempPath(p string) bool {
	for _, t := range []string{os.TempDir(), "/tmp", "/private/tmp", "/var/folders", "/private/var/folders"} {
		if t != "" && p != filepath.Clean(t) && within(p, filepath.Clean(t)) {
			return true
		}
	}
	return false
}

// resolvePath 把 p 解析为绝对路径：~ 展开为 HOME，相对路径以 cwd 为基准。
func resolvePath(p, cwd string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p)
}

// within 判断 p 是否等于 root 或在 root 之下。
func within(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func has(list []string, s string) bool {
	return slices.Contains(list, s)
}

// segment 是命令里的一段：一条简单命令，或单独一个圆括号。
type segment struct {
	words     []string       // 去掉重定向之后的词；没加引号的命令替换在词里只留 substPlaceholder
	targets   []string       // 重定向的目标文件；复制描述符（2>&1）与 heredoc 的定界符不算
	hereTexts []string       // here-string（<<<）的内容，是喂给命令的文字，不是文件
	substs    []substitution // 词与重定向目标里的命令替换，由 evalSubsts 单独裁决
	piped     bool           // 输出经管道进下一段；左括号恒为 true，进括号的输入由里面第一条命令接收
	subst     bool           // 左括号是进程替换 <( >( 或命令替换 $( 的开头，后者只在有 case 语句时才单独成段
	consumed  bool           // 输出会变成别的命令的参数或脚本，由 markConsumed 填写
}

// is 判断这一段是否就是单独一个圆括号 paren。
func (s segment) is(paren string) bool { return len(s.words) == 1 && s.words[0] == paren }

// closesGroup 判断这一段是否以子 shell、命令组或控制语句的结尾开头，后面接的管道收的是整组的输出。
func (s segment) closesGroup() bool {
	return len(s.words) > 0 && has([]string{")", "}", "done", "fi", "esac"}, s.words[0])
}

// splitSegments 把命令文本按 && || ; | 换行 括号 切成若干段，每段再按 shell 引号规则切词。
// 只处理单双引号与反斜杠转义，注释、续行与 heredoc 正文先由 stripNonCode 去掉；不展开变量与命令替换。
// 命令替换不拆开外层命令，后面的选项仍属于同一段；它的脚本另外记到所在段的 substs。
// 重定向连同描述符与目标从词里摘出去，写在命令前、选项之间或紧贴前一个词都一样，后面的规则只看剩下的词。
// 返回：各段命令，圆括号单独成段，供 dirTracker 识别子 shell；命令里有 case 语句时不留括号，
// 因为模式后面的右括号会被当成子 shell 结束，提前恢复目录就会漏拦。
func splitSegments(cmd string) []segment {
	code, substs := stripNonCode(cmd)
	sp := segSplitter{pending: substs}
	hasCase := caseInRe.MatchString(code)
	rs := []rune(code)
	for i := 0; i < len(rs); i++ {
		if end := sp.takeSubst(rs, i); end > i {
			i = end - 1
			continue
		}
		r := rs[i]
		var next rune
		if i+1 < len(rs) {
			next = rs[i+1]
		}
		switch {
		case sp.quote != 0:
			i = sp.inQuote(rs, i)
		case quoteOf(r, next) != 0:
			sp.quote = quoteOf(r, next)
			sp.inTok = true
			if sp.quote == ansiQuote {
				i++ // 越过 $，停在开头的单引号上
			}
		case r == '\\' && i+1 < len(rs):
			i++
			sp.write(rs[i])
		case r == ' ' || r == '\t':
			sp.flushTok()
		case r == '<' || r == '>' || r == '&' && next == '>':
			i = sp.redirect(rs, i)
		case r == '|' && next == '|':
			i++
			sp.flushSeg(false)
		case strings.ContainsRune("\n;|&()", r):
			sp.flushSeg(r == '|')
			if !hasCase {
				sp.paren(rs, i)
			}
		default:
			sp.write(r)
		}
	}
	sp.flushSeg(false)
	return sp.segs
}

// heredocRe 匹配 heredoc 的引出符与结束定界符，从 << 处开始匹配。
var heredocRe = regexp.MustCompile(`^<<-?\s*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?`)

// caseInRe 匹配 case 语句的开头「case 取值 in」：取值是一个词，或含引号、$、反引号（里面可以有空格）。
// 要求取值与 in 之间没有别的词，免得把 in case of … in … 这类英文说明当成语句。
var caseInRe = regexp.MustCompile("(?s)(?:^|[\\s;|&(){}!`])case\\s+(?:[^\\s\"'$`]*[\"'$`].*?|\\S+)\\s+in\\b")

// backquoteEscapes 去掉反引号里的一层转义，嵌套的反引号靠它露出来。
var backquoteEscapes = strings.NewReplacer("\\`", "`", `\\`, `\`, `\$`, `$`)

// stripNonCode 去掉命令文本里不会执行的部分：注释、行尾的反斜杠续行、heredoc 正文（提交说明、脚本源码是数据，不是命令）。
// 输入 cmd：原始命令文本。返回：其余字符原样保留的文本，引出 heredoc 的那一行也保留；没有结束定界符时正文一直删到末尾。
// 有 case 语句时注释也保留：模式后面的右括号会被当成 $( 的结束，引号层次随之错位，引号里的 # 会被误认成注释。
// substs 是各处命令替换，按出现的先后；只记最外面一层，里面的由裁决脚本时再拆。
func stripNonCode(cmd string) (code string, substs []substitution) {
	s := codeScanner{src: []rune(cmd), keepComments: caseInRe.MatchString(cmd)}
	for s.pos < len(s.src) {
		s.step()
	}
	return s.out.String(), s.substs
}

// substitution 是一处命令替换：$(…) 或反引号。
type substitution struct {
	at, end int    // 在 stripNonCode 输出文本里的起止位置，含两端的定界符，按字符计，不含 end
	script  string // 里面的脚本，取自原始文本：heredoc 正文还在，裁决它时才能重新识别
	bare    bool   // 没有写在双引号里
}

// openSubst 是还没读到结束符的命令替换。
type openSubst struct {
	substitution     // at 与 bare 已填好，其余读完才知道
	from         int // 脚本在原始文本里的起点
	depth        int // 它外面的嵌套层数，回到这一层就是读完了
}

// ansiQuote 在 codeScanner.closers 里代表 $'…'：结束符也是单引号，但里面的 \' 不结束它，要与普通单引号分开记。
const ansiQuote rune = -1

// codeScanner 是 stripNonCode 的扫描状态。
// 必须记录引号与括号的嵌套：漏记一层，"$(git log --format="%h # %s")" --no-verify 里的 # 就会被当成注释，
// 后面的选项随之漏查；所以拿不准是不是注释时一律不删。
type codeScanner struct {
	src          []rune
	pos          int
	out          strings.Builder
	written      int    // 已经输出的字符数
	closers      []rune // 各层嵌套的结束符，由外到内；取值为 ' " ) ` } 与 ansiQuote
	delim        string // 本行引出的 heredoc 的结束定界符，空串表示没有
	escapeEnd    int    // 上一个反斜杠转义结束的位置，紧跟其后的 # 属于同一个词
	keepComments bool   // 引号层次不可信，不删注释
	substs       []substitution
	open         *openSubst // 正在读的命令替换；nil 表示不在里面
}

// step 处理当前位置的一个语法单位，至少前移一个字符。
func (s *codeScanner) step() {
	r, top := s.at(0), s.top()
	switch {
	case r == '\n':
		s.keep(1)
		s.skipHeredocBody()
	case r == '\\' && top != '\'' && s.at(1) == '\n':
		s.pos += 2 // 续行：两个字符都不属于命令，留着会切出一个假词，把后面的子命令顶开
		s.escapeEnd = s.pos
	case r == '\\' && top != '\'':
		s.keep(2)
		s.escapeEnd = s.pos
	case top != 0 && r == top || top == ansiQuote && r == '\'':
		s.closers = s.closers[:len(s.closers)-1]
		s.endSubst()
		s.keep(1)
	case top == '\'' || top == ansiQuote:
		s.keep(1)
	default:
		s.stepUnquoted(r)
	}
}

// stepUnquoted 处理单引号之外的普通字符：算术式、新的一层嵌套、注释、heredoc 引出符。
func (s *codeScanner) stepUnquoted(r rune) {
	if n := s.arithmeticLen(); n > 0 {
		s.keep(n)
		return
	}
	if width, closer := s.opener(); width > 0 {
		s.beginSubst(width, closer)
		s.closers = append(s.closers, closer)
		s.keep(width)
		return
	}
	switch {
	case !s.inCode():
		s.keep(1)
	case r == '#' && s.atWordStart() && !s.keepComments:
		s.skipComment()
	case r == '<' && s.at(1) == '<' && s.at(2) == '<':
		s.keep(3) // here-string，后面没有正文
	case r == '<' && s.at(1) == '<':
		s.readDelim()
		s.keep(2)
	default:
		s.keep(1)
	}
}

// beginSubst 在当前的开始符引出命令替换时记下它的起点；已经在一处命令替换里时不记。
// 有 case 语句时不记没加引号的 $(：模式后面的右括号会被当成它的结束，剩下的脚本会混进外层命令；仍由切词按括号分段。
// 输入 width、closer：opener 的返回值。
func (s *codeScanner) beginSubst(width int, closer rune) {
	dollar := closer == ')' && width == len("$(")
	bare := !slices.Contains(s.closers, '"')
	if s.open != nil || !dollar && closer != '`' || dollar && bare && s.keepComments {
		return
	}
	s.open = &openSubst{
		substitution: substitution{at: s.written, bare: bare},
		from:         s.pos + width,
		depth:        len(s.closers),
	}
}

// endSubst 在当前的结束符正好结束所记的命令替换时，收下它的脚本。
func (s *codeScanner) endSubst() {
	if s.open == nil || len(s.closers) != s.open.depth {
		return
	}
	sub := s.open.substitution
	sub.end = s.written + 1 // 结束符随后由 step 输出
	sub.script = string(s.src[s.open.from:s.pos])
	if s.at(0) == '`' {
		sub.script = backquoteEscapes.Replace(sub.script)
	}
	s.substs = append(s.substs, sub)
	s.open = nil
}

// at 取当前位置之后第 n 个字符，越界为 0。
func (s *codeScanner) at(n int) rune {
	if s.pos+n >= len(s.src) {
		return 0
	}
	return s.src[s.pos+n]
}

// keep 原样输出 n 个字符并前移。
func (s *codeScanner) keep(n int) {
	end := min(s.pos+n, len(s.src))
	s.out.WriteString(string(s.src[s.pos:end]))
	s.written += end - s.pos
	s.pos = end
}

// top 返回最内层嵌套的结束符，不在任何嵌套里时为 0。
func (s *codeScanner) top() rune {
	if len(s.closers) == 0 {
		return 0
	}
	return s.closers[len(s.closers)-1]
}

// inCode 判断当前位置是否按命令解析：最外层、圆括号（子 shell、命令替换）或反引号内；引号与 ${…} 内不是。
func (s *codeScanner) inCode() bool {
	top := s.top()
	return top == 0 || top == ')' || top == '`'
}

// opener 判断当前位置是否开始一层嵌套。
// 返回：开始符的字符数与对应的结束符；不是开始符时 width 为 0。
func (s *codeScanner) opener() (width int, closer rune) {
	switch r, next := s.at(0), s.at(1); {
	case r == '$' && next == '(':
		return 2, ')'
	case r == '$' && next == '{':
		return 2, '}'
	case r == '$' && next == '\'' && s.inCode():
		return 2, ansiQuote
	case r == '(' && s.inCode():
		return 1, ')'
	case r == '"' || r == '`':
		return 1, r
	case r == '\'' && (s.inCode() || !slices.Contains(s.closers, '"')):
		return 1, r // 双引号内的撇号是普通字符，含 "${x:-it's}"
	}
	return 0, 0
}

// arithmeticLen 返回从当前位置开始的算术式 ((…)) 或 $((…)) 的字符数，不是算术式时为 0。
// 判定与 bash 相同：内层括号配平后紧跟 )) 才是算术式，((a) | b) 是嵌套的子 shell，里面仍可能有 heredoc。
func (s *codeScanner) arithmeticLen() int {
	open := 0
	if s.at(0) == '$' {
		open = 1
	} else if !s.inCode() {
		return 0
	}
	if s.at(open) != '(' || s.at(open+1) != '(' {
		return 0
	}
	depth := 0
	for n := open + 2; s.pos+n < len(s.src); n++ {
		switch s.at(n) {
		case '(':
			depth++
		case ')':
			if depth == 0 && s.at(n+1) == ')' {
				return n + 2
			}
			if depth == 0 {
				return 0
			}
			depth--
		}
	}
	return 0
}

// atWordStart 判断当前位置是否是一个词的开头。
// 不认右圆括号之后的位置：$(date)#x 里的 # 属于同一个词。
func (s *codeScanner) atWordStart() bool {
	if s.pos == 0 {
		return true
	}
	return s.pos != s.escapeEnd && strings.ContainsRune(" \t\n;|&(", s.src[s.pos-1])
}

// skipComment 跳到行尾，换行符留给 step 处理；反引号内的注释到反引号为止。
func (s *codeScanner) skipComment() {
	inBackquote := slices.Contains(s.closers, '`')
	for s.pos < len(s.src) && s.at(0) != '\n' && (!inBackquote || s.at(0) != '`') {
		s.pos++
	}
}

// readDelim 从当前的 << 处读出结束定界符；一行有多个 heredoc 时只认第一个，其余正文照常检查。
func (s *codeScanner) readDelim() {
	line := s.src[s.pos:]
	if i := slices.Index(line, '\n'); i >= 0 {
		line = line[:i]
	}
	if m := heredocRe.FindStringSubmatch(string(line)); m != nil && s.delim == "" {
		s.delim = m[1]
	}
}

// skipHeredocBody 在行首跳过本行 heredoc 的正文与结束定界符行；没有待读的 heredoc 时什么也不做。
func (s *codeScanner) skipHeredocBody() {
	for s.delim != "" && s.pos < len(s.src) {
		line := s.src[s.pos:]
		if i := slices.Index(line, '\n'); i >= 0 {
			line = line[:i]
		}
		s.pos = min(s.pos+len(line)+1, len(s.src))
		if strings.TrimLeft(string(line), "\t") == s.delim {
			break
		}
	}
	s.delim = ""
}

// segSplitter 是 splitSegments 的切词状态。
type segSplitter struct {
	segs  []segment
	cur   segment
	tok   strings.Builder
	inTok bool
	quote rune   // 当前引号的结束符，$'…' 记为 ansiQuote，0 表示不在引号内
	redir string // 还没等到目标的重定向符，空串表示没有

	pending []substitution // 还没走到的命令替换，按位置排列
}

// takeSubst 把开始于第 i 个字符或更早的命令替换归到当前段；没加引号的在词里换成占位，双引号里的原文留在词里。
// 返回：接着处理的下标；没有整体跳过时就是 i。
func (sp *segSplitter) takeSubst(rs []rune, i int) int {
	for len(sp.pending) > 0 && sp.pending[0].at <= i {
		sub := sp.pending[0]
		sp.pending = sp.pending[1:]
		sp.cur.substs = append(sp.cur.substs, sub)
		if !sub.bare || sub.at != i {
			continue
		}
		word := substPlaceholder
		if strings.Contains(string(rs[i:sub.end]), allowMarkerName) {
			word = markerPlaceholder
		}
		sp.tok.WriteString(word)
		sp.inTok = true
		return sub.end
	}
	return i
}

// quoteOf 判断字符 r（后一个是 next）是否开始一段引号。
// 返回：这段引号的结束符，$'…' 为 ansiQuote；不是引号时为 0。
func quoteOf(r, next rune) rune {
	switch {
	case r == '\'' || r == '"':
		return r
	case r == '$' && next == '\'':
		return ansiQuote
	}
	return 0
}

// inQuote 处理引号内的第 i 个字符，返回处理后的下标（转义会多吃一个字符）。
func (sp *segSplitter) inQuote(rs []rune, i int) int {
	r := rs[i]
	switch {
	case r == sp.quote || sp.quote == ansiQuote && r == '\'':
		sp.quote = 0
	case r == '\\' && sp.quote != '\'' && i+1 < len(rs):
		i++
		sp.tok.WriteRune(sp.unescape(rs[i]))
	default:
		sp.tok.WriteRune(r)
	}
	return i
}

// unescape 返回引号内反斜杠后的字符 r 代表的字符；只有 $'…' 里的 \n、\t 有特别含义，其余转义取字符本身。
func (sp *segSplitter) unescape(r rune) rune {
	if sp.quote != ansiQuote {
		return r
	}
	switch r {
	case 'n':
		return '\n'
	case 't':
		return '\t'
	}
	return r
}

// redirect 处理引号外从第 i 个字符开始的重定向符，下一个词由 flushTok 归为它的目标。
// 前面紧贴的词全是数字时是描述符，一并丢弃；否则先结束前一个词。
// 返回：重定向符最后一个字符的下标。
func (sp *segSplitter) redirect(rs []rune, i int) int {
	if rs[i] != '&' && sp.redir == "" && strings.Trim(sp.tok.String(), "0123456789") == "" {
		sp.tok.Reset()
		sp.inTok = false
	}
	sp.flushTok()
	end := i + 1
	for end < len(rs) && (rs[end] == '<' || rs[end] == '>') {
		end++
	}
	if end < len(rs) && has([]string{">&", "<&", ">|", "<<-"}, string(rs[i:end+1])) {
		end++
	}
	sp.redir = string(rs[i:end])
	return end - 1
}

func (sp *segSplitter) write(r rune) {
	sp.tok.WriteRune(r)
	sp.inTok = true
}

// flushTok 结束当前的词：前面有重定向符时按它的种类归类，否则是普通的词。
func (sp *segSplitter) flushTok() {
	if !sp.inTok {
		return
	}
	t, op := sp.tok.String(), sp.redir
	sp.tok.Reset()
	sp.inTok, sp.redir = false, ""
	switch {
	case op == "":
		sp.cur.words = append(sp.cur.words, t)
	case op == "<<<":
		sp.cur.hereTexts = append(sp.cur.hereTexts, t)
	case strings.HasPrefix(op, "<<"):
		// heredoc 的定界符，正文已由 stripNonCode 去掉
	case strings.HasSuffix(op, "&") && strings.Trim(t, "0123456789-") == "":
		// 复制或关闭描述符，如 2>&1、>&-
	default:
		sp.cur.targets = append(sp.cur.targets, t)
	}
}

// paren 在 rs[i] 是圆括号时把它单独记成一段，其他分隔符不记。左括号前面紧挨着 $ < > 时是命令替换或进程替换。
func (sp *segSplitter) paren(rs []rune, i int) {
	r := rs[i]
	if r != '(' && r != ')' {
		return
	}
	subst := r == '(' && i > 0 && strings.ContainsRune("$<>", rs[i-1])
	sp.segs = append(sp.segs, segment{words: []string{string(r)}, piped: r == '(', subst: subst})
}

// flushSeg 结束当前段；piped 表示它后面是管道。
// 右括号后面只有重定向或管道时，它们属于括号那一段。
func (sp *segSplitter) flushSeg(piped bool) {
	sp.flushTok()
	seg := sp.cur
	sp.cur, sp.redir = segment{}, ""
	seg.piped = piped
	if n := len(sp.segs); len(seg.words) == 0 && n > 0 && (piped || sp.segs[n-1].is(")")) {
		last := &sp.segs[n-1]
		last.targets = append(last.targets, seg.targets...)
		last.substs = append(last.substs, seg.substs...)
		last.piped = last.piped || piped
		return
	}
	if len(seg.words)+len(seg.targets)+len(seg.hereTexts) > 0 {
		sp.segs = append(sp.segs, seg)
	}
}
