// Package git —— IDEA 风格工作区操作。
//
// 这个文件补齐 git.go 里"只看分支、切分支"之外的工作流：未提交改动（分暂存区/
// 工作区两组，和 IntelliJ IDEA 的 Git 工具窗口一致）、暂存/取消暂存/回滚、提交、
// 推送、更新（pull）、差异、提交历史、贮藏（stash）与分支增删。
//
// 设计要点：
//   - 所有命令都在仓库根目录执行，路径一律是仓库相对路径（用 / 分隔），
//     并用 `--` 与命令参数隔开，避免以 '-' 开头的文件名被当成参数；
//   - git 的原始报错原样返回给用户（IDEA 也是把 stderr 直接摆出来），不翻译成
//     "操作失败"这种没有信息量的话；
//   - 不 spawn 交互：GIT_TERMINAL_PROMPT=0 让推送在缺凭据时快速失败而不是卡住。
package git

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Change 是一条未提交改动。IDEA 把"已暂存"与"未暂存"分两组显示；同一个文件
// 同时改了索引和工作区时，这里会有两条记录（Staged 各为 true/false）。
type Change struct {
	Path    string `json:"path"`              // 仓库相对路径，斜杠分隔
	Status  string `json:"status"`            // modified/added/deleted/renamed/copied/untracked/conflict
	Staged  bool   `json:"staged"`            // true=在暂存区，false=仅在工作区
	OldPath string `json:"oldPath,omitempty"` // 重命名/复制时的原路径
}

// Workspace 是一次 Git 工具窗口刷新拿到的全部信息。
type Workspace struct {
	Branch    string   `json:"branch"`
	Upstream  string   `json:"upstream,omitempty"`
	Ahead     int      `json:"ahead"`
	Behind    int      `json:"behind"`
	Changes   []Change `json:"changes"`
	Staged    int      `json:"staged"`
	Unstaged  int      `json:"unstaged"`
	Untracked int      `json:"untracked"`
	Conflicts int      `json:"conflicts"`
	// Operation 是进行中的多步操作：merge / rebase / cherry-pick / revert。
	// IDEA 在 Git 工具窗口顶部显示同样的提示，并给出 Abort 按钮。
	Operation string `json:"operation,omitempty"`
}

// CommitEntry 是一条提交历史（IDEA 的 Log 标签页）。
// 名字带 Entry 后缀是为了和本文件里的 Commit() 操作函数区分（Go 同包不能重名）。
type CommitEntry struct {
	Hash    string `json:"hash"`
	Author  string `json:"author"`
	Date    string `json:"date"` // YYYY-MM-DD
	Subject string `json:"subject"`
}

// StashEntry 是一条贮藏记录（IDEA 的 Shelf/Stash）。
type StashEntry struct {
	Ref     string `json:"ref"`     // stash@{0}
	Message string `json:"message"` // "WIP on main: abc123 subject"
	Branch  string `json:"branch,omitempty"`
}

// run 在仓库根执行一条 git 命令，返回 stdout。失败时把 stderr（没有就 stdout）
// 的原始文本作为错误——这是 IDEA 的口径：让用户看到 git 自己说了什么。
func run(repoRoot string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"LC_ALL=C", // 让 porcelain 的状态码与 --pretty=format 的字段名保持英文
	)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errOut.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return out.String(), nil
}

// resolveRoot 找到仓库根；不是仓库时给出明确错误。
func resolveRoot(dir string) (string, error) {
	root, ok := RepoRoot(dir)
	if !ok {
		return "", fmt.Errorf("目录 %s 不是 git 仓库", dir)
	}
	return root, nil
}

// statusOf 把 porcelain 的一个状态码翻译成可读状态。
func statusOf(c byte) string {
	switch c {
	case 'M':
		return "modified"
	case 'A':
		return "added"
	case 'D':
		return "deleted"
	case 'R':
		return "renamed"
	case 'C':
		return "copied"
	case 'U':
		return "conflict"
	case '?':
		return "untracked"
	default:
		return "modified"
	}
}

func meaningful(c byte) bool { return c != ' ' && c != '?' }

// Changes 列出工作区所有未提交改动，按路径排序；冲突排在最前（IDEA 的处理顺序）。
func Changes(dir string) (*Workspace, error) {
	root, err := resolveRoot(dir)
	if err != nil {
		return nil, err
	}
	branch, detached := ReadHead(root)
	ws := &Workspace{Branch: branch, Changes: []Change{}, Operation: operationAt(gitDir(root))}

	// -z 关掉路径引号，带空格/中文/换行的文件名也能正确解析；--branch 把分支与
	// upstream 的 ahead/behind 一并放在输出的头部（v1 格式以 "## " 开头）。
	out, err := run(root, "status", "--porcelain=v1", "-z", "--branch", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	parts := strings.Split(out, "\x00")
	for i := 0; i < len(parts); i++ {
		rec := parts[i]
		if rec == "" {
			continue
		}
		if strings.HasPrefix(rec, "## ") {
			head := strings.TrimPrefix(rec, "## ")
			// "main...origin/main [ahead 1, behind 2]"
			if idx := strings.Index(head, "..."); idx >= 0 {
				rest := head[idx+3:]
				if sp := strings.IndexAny(rest, " ["); sp >= 0 {
					ws.Upstream = rest[:sp]
				} else {
					ws.Upstream = rest
				}
				if b := strings.Index(rest, "[ahead "); b >= 0 {
					_, _ = fmt.Sscanf(rest[b:], "[ahead %d", &ws.Ahead)
				}
				if b := strings.Index(rest, "behind "); b >= 0 {
					_, _ = fmt.Sscanf(rest[b:], "behind %d", &ws.Behind)
				}
			}
			continue
		}
		if len(rec) < 4 {
			continue
		}
		x, y := rec[0], rec[1]
		path := rec[3:]
		old := ""
		if x == 'R' || x == 'C' || y == 'R' || y == 'C' {
			// -z + 重命名：newPath\0oldPath\0（新路径在前）
			if i+1 < len(parts) {
				i++
				old = parts[i]
			}
		}
		if x == '?' && y == '?' {
			ws.Changes = append(ws.Changes, Change{Path: path, Status: "untracked"})
			ws.Untracked++
			continue
		}
		if x == 'U' || y == 'U' || (x == 'A' && y == 'A') || (x == 'D' && y == 'D') {
			ws.Changes = append(ws.Changes, Change{Path: path, Status: "conflict"})
			ws.Conflicts++
			continue
		}
		if meaningful(x) {
			ws.Changes = append(ws.Changes, Change{Path: path, Status: statusOf(x), Staged: true, OldPath: old})
			ws.Staged++
		}
		if meaningful(y) {
			ws.Changes = append(ws.Changes, Change{Path: path, Status: statusOf(y), Staged: false, OldPath: old})
			ws.Unstaged++
		}
	}
	sort.SliceStable(ws.Changes, func(i, j int) bool {
		a, b := ws.Changes[i], ws.Changes[j]
		if a.Status == "conflict" && b.Status != "conflict" {
			return true
		}
		if b.Status == "conflict" && a.Status != "conflict" {
			return false
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Staged // 已暂存排在前面
	})
	if detached {
		ws.Branch = "(游离 HEAD) " + ws.Branch
	}
	return ws, nil
}

// normalizePaths 把相对路径规整成仓库相对路径（用 /），并拒绝绝对路径与 '..'
// 越界——文件操作只在项目内，这是 daemon 的硬约束。
func normalizePaths(root string, paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if filepath.IsAbs(p) {
			rel, err := filepath.Rel(root, p)
			if err != nil || strings.HasPrefix(rel, "..") {
				return nil, fmt.Errorf("路径越出项目目录: %s", p)
			}
			p = rel
		}
		p = filepath.ToSlash(filepath.Clean(p))
		if p == "." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
			return nil, fmt.Errorf("路径越出项目目录: %s", p)
		}
		out = append(out, p)
	}
	return out, nil
}

// withPaths 在命令末尾追加 "--" 与规整后的路径；paths 为空表示对整个仓库操作。
func withPaths(root string, args []string, paths []string) ([]string, error) {
	ps, err := normalizePaths(root, paths)
	if err != nil {
		return nil, err
	}
	args = append(args, "--")
	args = append(args, ps...)
	return args, nil
}

// Stage 把路径加入暂存区。paths 为空 = git add -A（等同 IDEA 的"全部加入"）。
func Stage(dir string, paths []string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	args := []string{"add"}
	if len(paths) == 0 {
		args = append(args, "-A")
	} else {
		args, err = withPaths(root, args, paths)
		if err != nil {
			return err
		}
	}
	_, err = run(root, args...)
	return err
}

// Unstage 把路径从暂存区移回工作区（git restore --staged，IDEA 的"从索引中移除"）。
func Unstage(dir string, paths []string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	args, err := withPaths(root, []string{"restore", "--staged"}, paths)
	if err != nil {
		return err
	}
	_, err = run(root, args...)
	return err
}

// Discard 回滚工作区改动（IDEA 的 Rollback）：已跟踪文件用 git restore，
// 未跟踪文件用 git clean -f 删除。只动显式给出的路径，绝不批量清理。
func Discard(dir string, paths []string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	ps, err := normalizePaths(root, paths)
	if err != nil {
		return err
	}
	if len(ps) == 0 {
		return errors.New("没有选中要回滚的文件")
	}
	ws, err := Changes(root)
	if err != nil {
		return err
	}
	untracked := map[string]bool{}
	for _, c := range ws.Changes {
		if c.Status == "untracked" && !c.Staged {
			untracked[c.Path] = true
		}
	}
	var tracked []string
	for _, p := range ps {
		if untracked[p] {
			args := append([]string{"clean", "-f", "--"}, p)
			if _, err := run(root, args...); err != nil {
				return err
			}
			continue
		}
		tracked = append(tracked, p)
	}
	if len(tracked) == 0 {
		return nil
	}
	args := append([]string{"restore", "--"}, tracked...)
	_, err = run(root, args...)
	return err
}

// Commit 提交暂存区。message 为空时 git 会打开编辑器——这里明确拒绝空消息，
// 避免 GUI 卡在一个看不见的编辑器上。amend 对应 IDEA 的 "Amend commit"。
func Commit(dir, message string, amend bool) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return errors.New("提交信息不能为空")
	}
	args := []string{"commit", "-m", message}
	if amend {
		args = append(args, "--amend")
	}
	_, err = run(root, args...)
	return err
}

// Push 推送当前分支；没有 upstream 时退回 git push -u origin HEAD（IDEA 首次推送的行为）。
func Push(dir string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if _, err := run(root, "rev-parse", "--abbrev-ref", "@{upstream}"); err != nil {
		_, err = run(root, "push", "-u", "origin", "HEAD")
		return err
	}
	_, err = run(root, "push")
	return err
}

// Pull 更新当前分支。strategy 为 "rebase" 时走 git pull --rebase，其余为合并式 pull。
func Pull(dir, strategy string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if strategy == "rebase" {
		_, err = run(root, "pull", "--rebase")
	} else {
		_, err = run(root, "pull")
	}
	return err
}

// Fetch 只拉取远端引用，不改工作区。
func Fetch(dir string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	_, err = run(root, "fetch", "--all", "--prune")
	return err
}

// Diff 返回某个文件的工作区差异（staged=true 时看暂存区差异），未传 path 时返回全部。
func Diff(dir, path string, staged bool) (string, error) {
	root, err := resolveRoot(dir)
	if err != nil {
		return "", err
	}
	args := []string{"diff", "--no-color"}
	if staged {
		args = append(args, "--cached")
	}
	if strings.TrimSpace(path) != "" {
		args, err = withPaths(root, args, []string{path})
		if err != nil {
			return "", err
		}
	}
	return run(root, args...)
}

// Log 返回最近的提交历史。limit<=0 时取 30 条。
func Log(dir string, limit int) ([]CommitEntry, error) {
	root, err := resolveRoot(dir)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 30
	}
	sep := "\x1f" // 字段分隔，避免提交信息里出现常规分隔符
	out, err := run(root, "log", "-n", fmt.Sprintf("%d", limit),
		"--pretty=format:%H"+sep+"%an"+sep+"%ad"+sep+"%s", "--date=short")
	if err != nil {
		return nil, err
	}
	return parseLog(out, sep), nil
}

// Stashes 列出贮藏。无贮藏时返回空列表而不是 nil，方便 JSON 序列化成 []。
func Stashes(dir string) ([]StashEntry, error) {
	root, err := resolveRoot(dir)
	if err != nil {
		return nil, err
	}
	out, err := run(root, "stash", "list", "--pretty=format:%gd%x1f%gs")
	if err != nil {
		return nil, err
	}
	stashes := []StashEntry{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		f := strings.SplitN(line, "\x1f", 2)
		s := StashEntry{Ref: f[0]}
		if len(f) > 1 {
			s.Message = f[1]
		}
		// "WIP on main: ..." / "On main: ..."
		if rest := strings.TrimPrefix(s.Message, "WIP on "); rest != s.Message {
			s.Branch = strings.SplitN(rest, ":", 2)[0]
		} else if rest := strings.TrimPrefix(s.Message, "On "); rest != s.Message {
			s.Branch = strings.SplitN(rest, ":", 2)[0]
		}
		stashes = append(stashes, s)
	}
	return stashes, nil
}

// Stash 贮藏当前改动（-u 把未跟踪文件也收进去，IDEA 的 Shelf 默认行为）。
func Stash(dir, message string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	args := []string{"stash", "push", "-u"}
	if m := strings.TrimSpace(message); m != "" {
		args = append(args, "-m", m)
	}
	_, err = run(root, args...)
	return err
}

// StashApply / StashPop / StashDrop 操作一条贮藏；ref 形如 stash@{0}。
func stashCmd(dir, action, ref string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if strings.TrimSpace(ref) == "" {
		ref = "stash@{0}"
	}
	_, err = run(root, "stash", action, ref)
	return err
}

func StashApply(dir, ref string) error { return stashCmd(dir, "apply", ref) }
func StashPop(dir, ref string) error   { return stashCmd(dir, "pop", ref) }
func StashDrop(dir, ref string) error  { return stashCmd(dir, "drop", ref) }

// CreateBranch 新建并切换分支（startPoint 为空时从当前 HEAD 出发）。
func CreateBranch(dir, name, startPoint string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("分支名不能为空")
	}
	args := []string{"checkout", "-b", name}
	if sp := strings.TrimSpace(startPoint); sp != "" {
		args = append(args, sp)
	}
	_, err = run(root, args...)
	return err
}

// DeleteBranch 删除本地分支；force=true 对应 git branch -D。
func DeleteBranch(dir, name string, force bool) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	flag := "-d"
	if force {
		flag = "-D"
	}
	_, err = run(root, "branch", flag, strings.TrimSpace(name))
	return err
}

// Merge 把另一分支合并进当前分支。
func Merge(dir, branch string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	_, err = run(root, "merge", strings.TrimSpace(branch))
	return err
}
