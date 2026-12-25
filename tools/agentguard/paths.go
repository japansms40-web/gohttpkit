package main

import (
	"path/filepath"
	"strings"
)

// evalEdit 裁决一次写文件。
// 输入 path：目标路径（绝对或相对 cwd）；cwd：相对路径的基准；root：仓库根，空串表示 cwd 不在仓库里。
// 返回：凭据文件、.git 内部、仓库外的放行标记 → deny；其余 → allow。
// 嵌套仓库、子模块与 worktree 里的 .git 同样算 .git 内部。
// 仓库外也查 .git：worktree 的 git 目录是 <主仓>/.git/worktrees/<名>，在 worktree 根之外。
// 门禁基础设施（钩子 / CI / lint / 守卫）不在这里拦：真正的放宽由治理守卫在改后、收尾、pre-push 与 CI 识别。
func evalEdit(path, cwd, root string) verdict {
	p := resolvePath(path, cwd)
	if isSecretPath(p) {
		return denyf("不得读写凭据文件（" + path + "），见 AGENTS.md「通用安全边界」")
	}
	if !within(p, root) {
		return evalOutsideEdit(p)
	}
	rel, _ := filepath.Rel(root, p)
	rel = filepath.ToSlash(rel)
	if insideGitDir(rel) {
		return denyf("不得直接改写 .git 内部文件（" + rel + "）")
	}
	return allowVerdict
}

// evalOutsideEdit 裁决写仓库外的文件：拒绝放行标记与任何 git 目录内部，其余放行。
// 输入 p：已解析的绝对路径。
func evalOutsideEdit(p string) verdict {
	if filepath.Base(p) == allowMarkerName {
		return denyf("放行标记只能由人创建或删除，agent 不得触碰 " + allowMarkerName)
	}
	if insideGitDir(p) {
		return denyf("不得直接改写 .git 内部文件（" + p + "）")
	}
	return allowVerdict
}

// insideGitDir 判断路径是否是某个 .git 本身或在它内部，不论 .git 在第几层。
// 按完整的目录段比较，.gitignore、.github、mirror.git 不受影响。
func insideGitDir(p string) bool {
	return has(strings.Split(filepath.ToSlash(p), "/"), ".git")
}

// evalRead 裁决一次读文件：只拦凭据文件。
func evalRead(path string) verdict {
	if isSecretPath(path) {
		return denyf("不得读取凭据文件（" + path + "），见 AGENTS.md「通用安全边界」")
	}
	return allowVerdict
}

// patchPaths 从 Codex apply_patch 文本里取出涉及的文件路径（Add / Update / Delete / Move to）。
func patchPaths(patch string) []string {
	var out []string
	for l := range strings.SplitSeq(patch, "\n") {
		for _, pre := range []string{"*** Add File: ", "*** Update File: ", "*** Delete File: ", "*** Move to: "} {
			if after, ok := strings.CutPrefix(l, pre); ok {
				out = append(out, strings.TrimSpace(after))
			}
		}
	}
	return out
}

func isPatch(cmd string) bool {
	return strings.HasPrefix(strings.TrimSpace(cmd), "*** Begin Patch")
}
