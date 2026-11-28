package service

// 3-way 逐块合并的服务面：读写都在项目目录内，写入沿用原文件权限；
// 所有块都解决后（remaining == 0）才 git add，和 IDEA 的“Apply 即标记已解决”一致。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"runlite/internal/git"
)

const conflictReadLimit = 8 << 20

func (s *Service) GitConflicts(key, path string) (*git.ConflictFile, error) {
	_, rel, full, err := s.conflictPath(key, path)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	if len(raw) > conflictReadLimit {
		return nil, fmt.Errorf("%s 超过 %d MB，不按文本冲突处理", rel, conflictReadLimit>>20)
	}
	return git.ParseConflicts(rel, string(raw)), nil
}

// GitResolveBlocks 按 choices 逐块解决；stage 表示全部解决后自动 git add。
func (s *Service) GitResolveBlocks(key, path string, choices []string, stage bool) (*git.ConflictFile, error) {
	dir, rel, full, err := s.conflictPath(key, path)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	if len(raw) > conflictReadLimit {
		return nil, fmt.Errorf("%s 超过 %d MB，不按文本冲突处理", rel, conflictReadLimit>>20)
	}
	resolved, remaining, err := git.ResolveConflicts(string(raw), choices)
	if err != nil {
		return nil, err
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(full); err == nil {
		mode = st.Mode().Perm()
	}
	if err := os.WriteFile(full, []byte(resolved), mode); err != nil {
		return nil, err
	}
	if remaining == 0 && stage {
		if err := git.Stage(dir, []string{rel}); err != nil {
			return nil, err
		}
	}
	return git.ParseConflicts(rel, resolved), nil
}

// conflictPath 校验路径在工程内，返回目录、相对路径与绝对路径。
func (s *Service) conflictPath(key, path string) (dir, rel, full string, err error) {
	dir, err = s.gitDirOf(key)
	if err != nil {
		return "", "", "", err
	}
	clean := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(path)), "/")
	if clean == "" {
		return "", "", "", fmt.Errorf("缺少文件路径")
	}
	if filepath.IsAbs(clean) || strings.HasPrefix(clean, "../") || clean == ".." {
		return "", "", "", fmt.Errorf("路径 %q 不在工程内", path)
	}
	full = filepath.Join(dir, filepath.FromSlash(clean))
	r, relErr := filepath.Rel(dir, full)
	if relErr != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", "", "", fmt.Errorf("路径 %q 不在工程内", path)
	}
	return dir, filepath.ToSlash(r), full, nil
}
