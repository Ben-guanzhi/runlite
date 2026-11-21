// Package git 提供项目仓库的分支读取与切换。
//
// 设计原则与 jrunner 的 GitInfo.swift 一致：读分支走文件系统（.git/HEAD、
// refs/heads/**、packed-refs），不 spawn git 进程，这样即使项目有几十个分支
// 也是毫秒级返回。只有 git status --porcelain 和 git checkout 才用 git 进程。
package git

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Status 是项目的 git 工作区状态快照。
type Status struct {
	Branch       string `json:"branch"`
	IsDetached   bool   `json:"isDetached"`
	IsDirty      bool   `json:"isDirty"`
	ChangedCount int    `json:"changedCount"`
	IsRepo       bool   `json:"isRepo"`
}

// RepoRoot 从 dir 向上走找到 .git 目录，返回仓库根路径。
// 限深 16 层：足够覆盖任何合理嵌套，又不会在深层目录树里做无谓遍历。
func RepoRoot(dir string) (string, bool) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	for i := 0; i < 16; i++ {
		if st, err := os.Stat(filepath.Join(abs, ".git")); err == nil {
			if st.IsDir() {
				return abs, true
			}
			// worktree / submodule 的 .git 是文件，里面写着 "gitdir: <path>"
			if st.Mode().IsRegular() {
				if raw, err := os.ReadFile(filepath.Join(abs, ".git")); err == nil {
					if line := strings.TrimSpace(string(raw)); strings.HasPrefix(line, "gitdir:") {
						return abs, true
					}
				}
			}
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return "", false
		}
		abs = parent
	}
	return "", false
}

// gitDir 返回 .git 目录的实际路径，处理 worktree / submodule 的情况。
func gitDir(repoRoot string) string {
	dotGit := filepath.Join(repoRoot, ".git")
	if st, err := os.Stat(dotGit); err == nil && st.IsDir() {
		return dotGit
	}
	if raw, err := os.ReadFile(dotGit); err == nil {
		if line := strings.TrimSpace(string(raw)); strings.HasPrefix(line, "gitdir:") {
			p := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
			if !filepath.IsAbs(p) {
				p = filepath.Join(repoRoot, p)
			}
			return p
		}
	}
	return dotGit
}

// ReadHead 读 .git/HEAD：ref: refs/heads/x → 分支名；原始 SHA → 游离 HEAD（短 SHA）。
func ReadHead(repoRoot string) (branch string, detached bool) {
	raw, err := os.ReadFile(filepath.Join(gitDir(repoRoot), "HEAD"))
	if err != nil {
		return "", false
	}
	content := strings.TrimSpace(string(raw))
	if strings.HasPrefix(content, "ref: refs/heads/") {
		return strings.TrimPrefix(content, "ref: refs/heads/"), false
	}
	// 游离 HEAD：HEAD 里直接是一个 SHA
	if len(content) >= 7 && isHex(content[:7]) {
		return content[:7], true
	}
	return "", false
}

func isHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return len(s) > 0
}

// LocalBranches 读本地分支列表：先读 refs/heads/** 松散引用，再读 packed-refs。
// 不 spawn git 进程，靠文件系统遍历，毫秒级完成。
func LocalBranches(repoRoot string) []string {
	gd := gitDir(repoRoot)
	branches := map[string]struct{}{}

	// 松散引用：.git/refs/heads/**
	refsHeads := filepath.Join(gd, "refs", "heads")
	_ = filepath.WalkDir(refsHeads, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		ref := strings.TrimSpace(string(raw))
		// 引用文件内容是 commit SHA，不是分支名；分支名就是相对路径
		rel, _ := filepath.Rel(refsHeads, path)
		if ref != "" && isHex(ref[:7]) {
			branches[filepath.ToSlash(rel)] = struct{}{}
		}
		return nil
	})

	// packed-refs：格式 "SHA refs/heads/branch"
	packedPath := filepath.Join(gd, "packed-refs")
	if raw, err := os.ReadFile(packedPath); err == nil {
		sc := bufio.NewScanner(strings.NewReader(string(raw)))
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "#") || line == "" {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			if strings.HasPrefix(fields[1], "refs/heads/") {
				name := strings.TrimPrefix(fields[1], "refs/heads/")
				if !strings.Contains(name, "/") || true {
					branches[name] = struct{}{}
				}
			}
		}
	}

	out := make([]string, 0, len(branches))
	for b := range branches {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool {
		// dev 优先排前面，方便选择
		if out[i] == "dev" {
			return true
		}
		if out[j] == "dev" {
			return false
		}
		return out[i] < out[j]
	})
	return out
}

// WorkingTreeStatus 跑 `git status --porcelain` 获取工作区是否有未提交改动。
// 这里必须用 git 进程：文件系统遍历无法区分"已修改未暂存"和"未修改"。
func WorkingTreeStatus(repoRoot string) (dirty bool, changed int, err error) {
	cmd := exec.Command("git", "status", "--porcelain", "--untracked-files=no", "--ignore-submodules=dirty")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
	)
	out, err := cmd.Output()
	if err != nil {
		return false, 0, fmt.Errorf("git status 失败: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, ln := range lines {
		if strings.TrimSpace(ln) != "" {
			changed++
		}
	}
	return changed > 0, changed, nil
}

// GetStatus 组合返回项目的完整 git 状态。
func GetStatus(dir string) (*Status, error) {
	root, ok := RepoRoot(dir)
	if !ok {
		return &Status{IsRepo: false}, nil
	}
	branch, detached := ReadHead(root)
	s := &Status{Branch: branch, IsDetached: detached, IsRepo: true}
	if dirty, count, err := WorkingTreeStatus(root); err == nil {
		s.IsDirty = dirty
		s.ChangedCount = count
	}
	return s, nil
}

// Checkout 切换分支。失败时返回 git 的原始错误输出，不是一句"失败了"。
func Checkout(dir, branch string) error {
	root, ok := RepoRoot(dir)
	if !ok {
		return errors.New("目录不是 git 仓库")
	}
	cmd := exec.Command("git", "checkout", branch)
	cmd.Dir = root
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	cmd.Stdout = &stderr
	// 必须先读完 stderr 再 waitUntilExit，否则管道缓冲区满了会死锁。
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("%s", msg)
		}
		return fmt.Errorf("git checkout 失败: %w", err)
	}
	return nil
}

// LsRemote 不需要：本地分支已经足够覆盖"显示 + 切换"的场景。

// Cache 提供带节流的状态缓存，供 daemon 在轮询时使用。
type Cache struct {
	mu    sync.Mutex
	entry map[string]cacheEntry
	ttl   time.Duration
}

type cacheEntry struct {
	status *Status
	at     time.Time
}

// NewCache 创建一个状态缓存，ttl 为缓存有效期。
func NewCache(ttl time.Duration) *Cache {
	if ttl <= 0 {
		ttl = 2 * time.Second
	}
	return &Cache{entry: map[string]cacheEntry{}, ttl: ttl}
}

// Get 获取缓存状态；未命中或过期时重新计算。force 跳过 TTL 检查。
func (c *Cache) Get(dir string, force bool) (*Status, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entry[dir]; ok && !force && time.Since(e.at) < c.ttl {
		return e.status, nil
	}
	s, err := GetStatus(dir)
	c.entry[dir] = cacheEntry{status: s, at: time.Now()}
	return s, err
}

// Invalidate 清除指定目录的缓存条目。
func (c *Cache) Invalidate(dir string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entry, dir)
}
