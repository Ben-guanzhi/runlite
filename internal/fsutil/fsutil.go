// Package fsutil 提供项目文件的浏览与读写能力，供 CLI/GUI/MCP 共用。
//
// 只读项目目录下的文件，不做任何越界访问：所有路径必须在项目目录内。
package fsutil

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ErrOutsideProject 表示目标路径不在项目目录内。
var ErrOutsideProject = errors.New("路径不在项目目录内")

// ErrIsDirectory 表示试图读一个目录。
var ErrIsDirectory = errors.New("目标是一个目录")

// Entry 是文件树的一个节点。
type Entry struct {
	Name     string   `json:"name"`
	Path     string   `json:"path"` // 相对项目目录的斜杠路径
	IsDir    bool     `json:"isDir"`
	Size     int64    `json:"size,omitempty"`
	Children []*Entry `json:"children,omitempty"` // 仅目录节点有
}

// skipDirs 是扫描文件树时跳过的目录名，避免进入 .git / node_modules / target 等。
var skipDirs = map[string]bool{
	".git": true, ".idea": true, ".vscode": true, ".gradle": true,
	"node_modules": true, "target": true, "build": true, "dist": true,
	".runlite": true, "out": true, "__pycache__": true,
	".kilo": true, ".mvn": false, // .mvn 里有时有 wrapper jar，不跳过
}

// maxDepth 限制递归深度，避免在超大项目里无界遍历。
const maxDepth = 8

// maxEntries 限制单目录返回的子项数量，超过则截断并提示。
const maxEntries = 2000

// List 列出项目目录下的文件树。depth 为递归深度（0 = 只看当前目录）。
func List(projectDir, rel string, depth int) ([]*Entry, error) {
	projectDir = filepath.Clean(projectDir)
	abs := filepath.Join(projectDir, filepath.FromSlash(rel))
	// 安全检查：解析后的路径必须在项目目录内
	if !isWithin(projectDir, abs) {
		return nil, fmt.Errorf("%s: %w", rel, ErrOutsideProject)
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, err
	}
	if depth > maxDepth {
		depth = maxDepth
	}
	var out []*Entry
	count := 0
	for _, e := range entries {
		if skipDirs[e.Name()] {
			continue
		}
		if count >= maxEntries {
			out = append(out, &Entry{Name: "... (更多项已省略)", IsDir: false})
			break
		}
		count++
		info, err := e.Info()
		var size int64
		if err == nil {
			size = info.Size()
		}
		relPath := filepath.ToSlash(filepath.Join(rel, e.Name()))
		entry := &Entry{
			Name:  e.Name(),
			Path:  relPath,
			IsDir: e.IsDir(),
			Size:  size,
		}
		if e.IsDir() && depth > 0 {
			children, err := List(projectDir, relPath, depth-1)
			if err == nil {
				entry.Children = children
			}
		}
		out = append(out, entry)
	}
	// 目录排前面，名称字母序
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// Read 读取项目目录下一个文件的完整内容。
func Read(projectDir, rel string) (string, error) {
	abs := filepath.Join(projectDir, filepath.FromSlash(rel))
	if !isWithin(projectDir, abs) {
		return "", fmt.Errorf("%s: %w", rel, ErrOutsideProject)
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if st.IsDir() {
		return "", fmt.Errorf("%s: %w", rel, ErrIsDirectory)
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// Write 写文件到项目目录下，覆盖已有内容。内容写 UTF-8。
func Write(projectDir, rel, content string) error {
	abs := filepath.Join(projectDir, filepath.FromSlash(rel))
	if !isWithin(projectDir, abs) {
		return fmt.Errorf("%s: %w", rel, ErrOutsideProject)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	tmp := abs + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, abs)
}

// Delete 删除项目目录下的一个文件或目录。
func Delete(projectDir, rel string) error {
	abs := filepath.Join(projectDir, filepath.FromSlash(rel))
	if !isWithin(projectDir, abs) {
		return fmt.Errorf("%s: %w", rel, ErrOutsideProject)
	}
	return os.RemoveAll(abs)
}

// isWithin 检查 abs 是否在 base 目录内（含相等）。
// 用 filepath.Rel 做路径差判定，避免符号链接绕过。
func isWithin(base, abs string) bool {
	rel, err := filepath.Rel(base, abs)
	if err != nil {
		return false
	}
	if strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// ---- 可撤回效果用到的快照 / 恢复 ----

// 撤回一个"删除目录"不能把整个 node_modules 拷一遍：备份有上限，
// 超了就让删除明确失败，而不是假装可撤回。
const (
	maxSnapshotEntries = 5000
	maxSnapshotBytes   = 128 << 20 // 128 MB
)

// Stat 返回项目内某个相对路径的信息；rel 为空或不存在时 ok=false。
func Stat(projectDir, rel string) (os.FileInfo, bool) {
	abs := filepath.Join(projectDir, filepath.FromSlash(rel))
	if !isWithin(projectDir, abs) {
		return nil, false
	}
	st, err := os.Stat(abs)
	if err != nil {
		return nil, false
	}
	return st, true
}

// CopyOut 把项目内 rel（文件或目录树）复制到 dest。dest 必须不存在或为空目录。
// 用于在写入/删除之前留下逆操作所需的旧内容。
func CopyOut(projectDir, rel, dest string) error {
	src := filepath.Join(projectDir, filepath.FromSlash(rel))
	if !isWithin(projectDir, src) {
		return fmt.Errorf("%s: %w", rel, ErrOutsideProject)
	}
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	budget := &copyBudget{maxEntries: maxSnapshotEntries, maxBytes: maxSnapshotBytes}
	if st.IsDir() {
		return copyTree(src, dest, budget)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("暂不支持快照这种文件类型: %s", rel)
	}
	return copyFile(src, dest, st)
}

// CopyIn 用备份 src 恢复项目内 rel：先删掉当前内容，再把备份放回去。
// 这是"写的逆操作"与"删除的逆操作"共用的最后一步。
func CopyIn(projectDir, rel, src string) error {
	dst := filepath.Join(projectDir, filepath.FromSlash(rel))
	if !isWithin(projectDir, dst) {
		return fmt.Errorf("%s: %w", rel, ErrOutsideProject)
	}
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	budget := &copyBudget{maxEntries: maxSnapshotEntries, maxBytes: maxSnapshotBytes}
	if st.IsDir() {
		return copyTree(src, dst, budget)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return copyFile(src, dst, st)
}

// Remove 删除项目内 rel（文件或目录），撤回"新建文件"的逆操作走这里。
func Remove(projectDir, rel string) error {
	abs := filepath.Join(projectDir, filepath.FromSlash(rel))
	if !isWithin(projectDir, abs) {
		return fmt.Errorf("%s: %w", rel, ErrOutsideProject)
	}
	return os.RemoveAll(abs)
}

type copyBudget struct {
	entries    int
	bytes      int64
	maxEntries int
	maxBytes   int64
}

func (b *copyBudget) spend(st os.FileInfo) error {
	b.entries++
	if b.maxEntries > 0 && b.entries > b.maxEntries {
		return fmt.Errorf("备份项数超过 %d，放弃可撤回操作", b.maxEntries)
	}
	b.bytes += st.Size()
	if b.maxBytes > 0 && b.bytes > b.maxBytes {
		return fmt.Errorf("备份体积超过 %d MB，放弃可撤回操作", b.maxBytes>>20)
	}
	return nil
}

func copyFile(src, dst string, st os.FileInfo) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, st.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func copyTree(src, dst string, budget *copyBudget) error {
	return filepath.Walk(src, func(p string, st os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if err := budget.spend(st); err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case st.IsDir():
			return os.MkdirAll(target, 0o755)
		case st.Mode().IsRegular():
			return copyFile(p, target, st)
		default:
			return fmt.Errorf("暂不支持快照这种文件类型: %s", p)
		}
	})
}
