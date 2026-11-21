// Package git —— IDEA Git 工具窗口里剩下的那些动作。
//
// workspace.go 覆盖了"看改动 → 暂存 → 提交 → 推送 → 更新 → 贮藏 → 分支"这条主路径；
// 这个文件补上 IDEA 的 Branches / Log / 冲突提示里其余按钮：
//
//	merge / rebase / cherry-pick / revert 的进行中状态与 abort
//	reset（soft / mixed / hard）、分支重命名、提交 / 分支的游离切换
//	tag 列表 / 新建 / 删除 / 推送，remote 列表 / 添加 / 删除，强制推送
//	blame（IDEA 的 Annotate）、提交详情（改了哪些文件）、提交 / 版本之间的 diff
//	文件历史（IDEA 的 Show History）、冲突文件按 ours / theirs 解决
//
// 口径与 workspace.go 一致：仓库根执行、路径用仓库相对路径、git 原始 stderr 原样返回。
package git

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// checkArg 拒绝空值以及以 '-' 开头的引用名。
// 分支、提交、标签都是用户输入，直接拼进 git 参数会被当成选项（如 --upload-pack），
// 这里统一在入口拦掉，而不是指望每个调用点自己记得。
func checkArg(kind, v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return fmt.Errorf("%s不能为空", kind)
	}
	if strings.HasPrefix(v, "-") {
		return fmt.Errorf("%s不能以 - 开头: %s", kind, v)
	}
	return nil
}

// operationAt 读 .git 下的状态文件判断进行中的多步操作：IDEA 在 Git 工具窗口顶部
// 显示 "Merging" / "Rebasing"，并给出 Abort 按钮。
func operationAt(gd string) string {
	exists := func(rel string) bool {
		_, err := os.Stat(filepath.Join(gd, rel))
		return err == nil
	}
	switch {
	case exists("MERGE_HEAD"):
		return "merge"
	case exists("CHERRY_PICK_HEAD"):
		return "cherry-pick"
	case exists("REVERT_HEAD"):
		return "revert"
	case exists("rebase-merge") || exists("rebase-apply"):
		return "rebase"
	}
	return ""
}

// Operation 返回仓库当前进行中的多步操作（merge / rebase / cherry-pick / revert），
// 没有则返回空串。
func Operation(dir string) string {
	root, err := resolveRoot(dir)
	if err != nil {
		return ""
	}
	return operationAt(gitDir(root))
}

// Abort 中止进行中的合并 / 变基 / 拣选 / 回退。operation 为空时按状态文件自动判断。
func Abort(dir, operation string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	op := strings.ToLower(strings.TrimSpace(operation))
	if op == "" {
		op = operationAt(gitDir(root))
	}
	switch op {
	case "merge":
		_, err = run(root, "merge", "--abort")
	case "rebase":
		_, err = run(root, "rebase", "--abort")
	case "cherry-pick":
		_, err = run(root, "cherry-pick", "--abort")
	case "revert":
		_, err = run(root, "revert", "--abort")
	case "":
		return errors.New("没有进行中的合并、变基、拣选或回退")
	default:
		return fmt.Errorf("未知的进行中操作 %q（可用 merge/rebase/cherry-pick/revert）", operation)
	}
	return err
}

// Rebase 把当前分支变基到 onto 上（IDEA 的 "Rebase Current onto Selected"）。
func Rebase(dir, onto string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if err := checkArg("变基目标", onto); err != nil {
		return err
	}
	_, err = run(root, "rebase", strings.TrimSpace(onto))
	return err
}

// CherryPick 把若干提交拣选到当前分支（按给定顺序）。
func CherryPick(dir string, commits []string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if len(commits) == 0 {
		return errors.New("没有要拣选的提交")
	}
	args := []string{"cherry-pick"}
	for _, c := range commits {
		if err := checkArg("提交", c); err != nil {
			return err
		}
		args = append(args, strings.TrimSpace(c))
	}
	_, err = run(root, args...)
	return err
}

// RevertCommit 生成一条反向提交（IDEA Log 的 "Revert Commit"）。
// --no-edit：不打开编辑器，沿用 git 生成的默认信息。
func RevertCommit(dir, commit string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if err := checkArg("提交", commit); err != nil {
		return err
	}
	_, err = run(root, "revert", "--no-edit", strings.TrimSpace(commit))
	return err
}

// Reset 把当前分支重置到 revision（IDEA 的 "Reset Current Branch to Here…"）。
// mode: soft 只动引用，mixed（默认）连暂存区一起回退，hard 连工作区一起丢弃。
func Reset(dir, revision, mode string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if err := checkArg("重置目标", revision); err != nil {
		return err
	}
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" {
		m = "mixed"
	}
	switch m {
	case "soft", "mixed", "hard":
	default:
		return fmt.Errorf("未知的重置模式 %q（可用 soft/mixed/hard）", mode)
	}
	_, err = run(root, "reset", "--"+m, strings.TrimSpace(revision))
	return err
}

// RenameBranch 重命名分支；old 为空表示重命名当前分支。
func RenameBranch(dir, old, new string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if err := checkArg("新分支名", new); err != nil {
		return err
	}
	args := []string{"branch", "-m"}
	if o := strings.TrimSpace(old); o != "" {
		if err := checkArg("旧分支名", o); err != nil {
			return err
		}
		args = append(args, o)
	}
	args = append(args, strings.TrimSpace(new))
	_, err = run(root, args...)
	return err
}

// CheckoutRevision 以游离 HEAD 切到某个提交（IDEA Log 的 "Checkout Revision"）。
func CheckoutRevision(dir, revision string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if err := checkArg("提交", revision); err != nil {
		return err
	}
	_, err = run(root, "checkout", "--detach", strings.TrimSpace(revision))
	return err
}

// CheckoutTracking 检出远端分支并在本地建立跟踪分支（IDEA 的 "Checkout" 远端分支）。
func CheckoutTracking(dir, remoteBranch string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if err := checkArg("远端分支", remoteBranch); err != nil {
		return err
	}
	_, err = run(root, "checkout", "-t", strings.TrimSpace(remoteBranch))
	return err
}

// RemoteBranches 列出远端分支（形如 origin/main），供分支对话框显示。
func RemoteBranches(dir string) ([]string, error) {
	root, err := resolveRoot(dir)
	if err != nil {
		return nil, err
	}
	out, err := run(root, "for-each-ref", "--format=%(refname:short)", "refs/remotes")
	if err != nil {
		return nil, err
	}
	branches := []string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		// "origin/HEAD" 是符号引用，不是一个可检出的分支
		if line == "" || strings.HasSuffix(line, "/HEAD") {
			continue
		}
		branches = append(branches, line)
	}
	sort.Strings(branches)
	return branches, nil
}

// ---- Tag ----

// TagEntry 是一条标签（IDEA 的 Log 里 Tags 节点 + 分支弹窗的标签分组）。
type TagEntry struct {
	Name    string `json:"name"`
	Hash    string `json:"hash"`
	Date    string `json:"date"`
	Subject string `json:"subject,omitempty"`
}

// Tags 列出全部标签，按创建时间倒序（和 IDEA 的标签列表一致）。
func Tags(dir string) ([]TagEntry, error) {
	root, err := resolveRoot(dir)
	if err != nil {
		return nil, err
	}
	sep := "\x1f"
	out, err := run(root, "for-each-ref", "--sort=-creatordate",
		"--format=%(refname:short)"+sep+"%(objectname:short)"+sep+"%(creatordate:short)"+sep+"%(subject)",
		"refs/tags")
	if err != nil {
		return nil, err
	}
	tags := []TagEntry{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		f := strings.Split(line, sep)
		if len(f) < 3 {
			continue
		}
		t := TagEntry{Name: f[0], Hash: f[1], Date: f[2]}
		if len(f) > 3 {
			t.Subject = f[3]
		}
		tags = append(tags, t)
	}
	return tags, nil
}

// CreateTag 新建标签。message 非空时是附注标签（-a -m），否则是轻量标签。
// revision 为空表示打在 HEAD 上。
func CreateTag(dir, name, message, revision string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if err := checkArg("标签名", name); err != nil {
		return err
	}
	args := []string{"tag"}
	if msg := strings.TrimSpace(message); msg != "" {
		args = append(args, "-a", "-m", msg)
	}
	args = append(args, strings.TrimSpace(name))
	if rev := strings.TrimSpace(revision); rev != "" {
		if err := checkArg("提交", rev); err != nil {
			return err
		}
		args = append(args, rev)
	}
	_, err = run(root, args...)
	return err
}

// DeleteTag 删除本地标签。
func DeleteTag(dir, name string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if err := checkArg("标签名", name); err != nil {
		return err
	}
	_, err = run(root, "tag", "-d", strings.TrimSpace(name))
	return err
}

// PushTag 把单个标签推到远端（默认 origin）。
func PushTag(dir, remote, name string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if err := checkArg("标签名", name); err != nil {
		return err
	}
	r := strings.TrimSpace(remote)
	if r == "" {
		r = "origin"
	}
	_, err = run(root, "push", r, "refs/tags/"+strings.TrimSpace(name))
	return err
}

// PushTags 把所有标签推到远端（默认 origin）。
func PushTags(dir, remote string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	r := strings.TrimSpace(remote)
	if r == "" {
		r = "origin"
	}
	_, err = run(root, "push", r, "--tags")
	return err
}

// PushForce 用 --force-with-lease 覆盖远端历史：比 --force 安全，
// 远端在你不注意时前进过就会失败，而不是把别人的提交抹掉。
func PushForce(dir string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if _, err := run(root, "rev-parse", "--abbrev-ref", "@{upstream}"); err != nil {
		_, err = run(root, "push", "-u", "origin", "HEAD", "--force-with-lease")
		return err
	}
	_, err = run(root, "push", "--force-with-lease")
	return err
}

// ---- Remote ----

// RemoteEntry 是一条远端仓库配置。
type RemoteEntry struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Remotes 列出远端及其 fetch URL。
func Remotes(dir string) ([]RemoteEntry, error) {
	root, err := resolveRoot(dir)
	if err != nil {
		return nil, err
	}
	out, err := run(root, "remote", "-v")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	remotes := []RemoteEntry{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || !strings.HasPrefix(fields[2], "(fetch)") {
			continue
		}
		if seen[fields[0]] {
			continue
		}
		seen[fields[0]] = true
		remotes = append(remotes, RemoteEntry{Name: fields[0], URL: fields[1]})
	}
	sort.Slice(remotes, func(i, j int) bool { return remotes[i].Name < remotes[j].Name })
	return remotes, nil
}

// AddRemote 添加远端。
func AddRemote(dir, name, url string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if err := checkArg("远端名", name); err != nil {
		return err
	}
	if strings.TrimSpace(url) == "" {
		return errors.New("远端 URL 不能为空")
	}
	_, err = run(root, "remote", "add", strings.TrimSpace(name), strings.TrimSpace(url))
	return err
}

// RemoveRemote 删除远端配置（只动本地配置，不删远端仓库）。
func RemoveRemote(dir, name string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	if err := checkArg("远端名", name); err != nil {
		return err
	}
	_, err = run(root, "remote", "remove", strings.TrimSpace(name))
	return err
}

// ---- Blame（IDEA 的 Annotate） ----

// BlameLine 是一行代码的追溯结果。
type BlameLine struct {
	Line   int    `json:"line"`
	Hash   string `json:"hash"`
	Author string `json:"author"`
	Date   string `json:"date"`
	Text   string `json:"text"`
}

// BlameResult 是一个文件的追溯结果。
type BlameResult struct {
	Path  string      `json:"path"`
	Lines []BlameLine `json:"lines"`
}

// Blame 逐行追溯文件（git blame --line-porcelain）。--line-porcelain 对每一行
// 都重放完整的提交信息，所以每条记录都能独立解析，不必跨行记住上下文。
func Blame(dir, path string) (*BlameResult, error) {
	root, err := resolveRoot(dir)
	if err != nil {
		return nil, err
	}
	ps, err := normalizePaths(root, []string{path})
	if err != nil {
		return nil, err
	}
	if len(ps) == 0 {
		return nil, errors.New("blame 必须指定文件")
	}
	out, err := run(root, "blame", "--line-porcelain", "--", ps[0])
	if err != nil {
		return nil, err
	}
	res := &BlameResult{Path: ps[0], Lines: []BlameLine{}}
	cur := BlameLine{}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "\t") {
			cur.Text = strings.TrimPrefix(line, "\t")
			cur.Line = len(res.Lines) + 1
			res.Lines = append(res.Lines, cur)
			cur = BlameLine{}
			continue
		}
		if line == "" {
			continue
		}
		// 记录头：<sha> <orig-line> <final-line> [count]。边界提交的 sha 带 '^' 前缀。
		if f := strings.Fields(line); len(f) >= 3 {
			sha := strings.TrimPrefix(f[0], "^")
			if isHex(sha) && len(sha) >= 7 {
				if n, convErr := parsePositive(f[2]); convErr == nil {
					cur.Hash = sha
					cur.Line = n
				}
				continue
			}
		}
		if author, ok := strings.CutPrefix(line, "author "); ok {
			cur.Author = strings.TrimSpace(author)
			continue
		}
		if ts, ok := strings.CutPrefix(line, "author-time "); ok {
			var sec int64
			if _, scanErr := fmt.Sscanf(strings.TrimSpace(ts), "%d", &sec); scanErr == nil && sec > 0 {
				cur.Date = time.Unix(sec, 0).Format("2006-01-02")
			}
			continue
		}
	}
	return res, nil
}

func parsePositive(s string) (int, error) {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, errors.New("not a number")
		}
		n = n*10 + int(r-'0')
	}
	if n <= 0 {
		return 0, errors.New("not positive")
	}
	return n, nil
}

// ---- 提交详情 / 文件历史 / 版本比较 ----

// CommitFile 是某次提交里改动的一个文件。
type CommitFile struct {
	Path    string `json:"path"`
	OldPath string `json:"oldPath,omitempty"`
	Status  string `json:"status"` // added/modified/deleted/renamed/copied
}

// CommitDetail 是 IDEA Log 里选中一条提交后看到的内容：信息 + 改动文件。
type CommitDetail struct {
	Hash    string       `json:"hash"`
	Author  string       `json:"author"`
	Date    string       `json:"date"`
	Subject string       `json:"subject"`
	Files   []CommitFile `json:"files"`
}

// CommitDetailOf 读一次提交的元信息与改动文件列表。
func CommitDetailOf(dir, hash string) (*CommitDetail, error) {
	root, err := resolveRoot(dir)
	if err != nil {
		return nil, err
	}
	if err := checkArg("提交", hash); err != nil {
		return nil, err
	}
	sep := "\x1f"
	out, err := run(root, "show", "--no-color", "--name-status", "-M",
		"--date=short", "--format=%H"+sep+"%an"+sep+"%ad"+sep+"%s", strings.TrimSpace(hash))
	if err != nil {
		return nil, err
	}
	d := &CommitDetail{Files: []CommitFile{}}
	lines := strings.Split(out, "\n")
	if len(lines) > 0 {
		f := strings.Split(lines[0], sep)
		if len(f) >= 4 {
			d.Hash, d.Author, d.Date, d.Subject = f[0], f[1], f[2], strings.Join(f[3:], sep)
		}
	}
	for _, line := range lines[1:] {
		fields := strings.Split(line, "\t")
		if len(fields) < 2 || !isStatusLetter(fields[0]) {
			continue
		}
		code := fields[0][0]
		fc := CommitFile{Status: commitFileStatus(code)}
		if code == 'R' || code == 'C' {
			if len(fields) < 3 {
				continue
			}
			fc.OldPath, fc.Path = fields[1], fields[2]
		} else {
			fc.Path = fields[1]
		}
		d.Files = append(d.Files, fc)
	}
	return d, nil
}

func isStatusLetter(s string) bool {
	if s == "" {
		return false
	}
	switch s[0] {
	case 'A', 'M', 'D', 'R', 'C', 'T', 'U':
		return true
	}
	return false
}

func commitFileStatus(code byte) string {
	switch code {
	case 'A':
		return "added"
	case 'D':
		return "deleted"
	case 'R':
		return "renamed"
	case 'C':
		return "copied"
	default:
		return "modified"
	}
}

// CommitDiff 返回一次提交的差异文本；path 非空时只显示该文件。
func CommitDiff(dir, hash, path string) (string, error) {
	root, err := resolveRoot(dir)
	if err != nil {
		return "", err
	}
	if err := checkArg("提交", hash); err != nil {
		return "", err
	}
	args := []string{"show", "--no-color", "--format=", "-M", strings.TrimSpace(hash)}
	if p := strings.TrimSpace(path); p != "" {
		ps, err := normalizePaths(root, []string{p})
		if err != nil {
			return "", err
		}
		args = append(args, "--")
		args = append(args, ps...)
	}
	return run(root, args...)
}

// FileLog 返回某个文件的历史提交（IDEA 的 Show History）。
// --follow 让重命名之前的提交也能串起来。
func FileLog(dir, path string, limit int) ([]CommitEntry, error) {
	root, err := resolveRoot(dir)
	if err != nil {
		return nil, err
	}
	ps, err := normalizePaths(root, []string{path})
	if err != nil {
		return nil, err
	}
	if len(ps) == 0 {
		return nil, errors.New("文件历史必须指定文件")
	}
	if limit <= 0 {
		limit = 30
	}
	sep := "\x1f"
	out, err := run(root, "log", "--follow", "-n", fmt.Sprintf("%d", limit),
		"--pretty=format:%H"+sep+"%an"+sep+"%ad"+sep+"%s", "--date=short", "--", ps[0])
	if err != nil {
		return nil, err
	}
	return parseLog(out, sep), nil
}

// Compare 比较两个版本；to 为空时和 working tree 比（IDEA 的 Compare with Local）。
func Compare(dir, from, to, path string) (string, error) {
	root, err := resolveRoot(dir)
	if err != nil {
		return "", err
	}
	if err := checkArg("起始版本", from); err != nil {
		return "", err
	}
	spec := strings.TrimSpace(from)
	if t := strings.TrimSpace(to); t != "" {
		if err := checkArg("目标版本", t); err != nil {
			return "", err
		}
		spec += ".." + t
	}
	args := []string{"diff", "--no-color", spec}
	if p := strings.TrimSpace(path); p != "" {
		ps, err := normalizePaths(root, []string{p})
		if err != nil {
			return "", err
		}
		args = append(args, "--")
		args = append(args, ps...)
	}
	return run(root, args...)
}

// ResolveConflict 按 ours / theirs 解决冲突文件，并把它标记为已解决（git add）。
// IDEA 的冲突对话框有 "Accept Yours" / "Accept Theirs"；这里做成同样的整文件选择，
// 不做逐块合并（逐块需要 3-way 编辑器，不在这一版范围内）。
func ResolveConflict(dir string, paths []string, side string) error {
	root, err := resolveRoot(dir)
	if err != nil {
		return err
	}
	ps, err := normalizePaths(root, paths)
	if err != nil {
		return err
	}
	if len(ps) == 0 {
		return errors.New("没有选中要解决冲突的文件")
	}
	s := strings.ToLower(strings.TrimSpace(side))
	if s != "ours" && s != "theirs" {
		return fmt.Errorf("未知的解决方式 %q（可用 ours/theirs）", side)
	}
	args := append([]string{"checkout", "--" + s, "--"}, ps...)
	if _, err := run(root, args...); err != nil {
		return err
	}
	args = append([]string{"add", "--"}, ps...)
	_, err = run(root, args...)
	return err
}

// parseLog 解析 "<hash><sep><author><sep><date><sep><subject>" 形式的 --pretty 输出。
func parseLog(out, sep string) []CommitEntry {
	commits := []CommitEntry{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		f := strings.Split(line, sep)
		if len(f) < 4 {
			continue
		}
		commits = append(commits, CommitEntry{
			Hash:    f[0],
			Author:  f[1],
			Date:    f[2],
			Subject: strings.Join(f[3:], sep),
		})
	}
	return commits
}
