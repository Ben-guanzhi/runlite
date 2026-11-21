package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func TestCopyOutAndInRestoresFile(t *testing.T) {
	proj := t.TempDir()
	write(t, filepath.Join(proj, "application.yml"), "old: true\n")
	bak := filepath.Join(t.TempDir(), "bak", "application.yml")

	if err := CopyOut(proj, "application.yml", bak); err != nil {
		t.Fatalf("CopyOut: %v", err)
	}
	if got := read(t, bak); got != "old: true\n" {
		t.Fatalf("备份内容 = %q", got)
	}
	write(t, filepath.Join(proj, "application.yml"), "new: true\n")
	if err := CopyIn(proj, "application.yml", bak); err != nil {
		t.Fatalf("CopyIn: %v", err)
	}
	if got := read(t, filepath.Join(proj, "application.yml")); got != "old: true\n" {
		t.Fatalf("恢复后 = %q", got)
	}
}

func TestCopyOutAndInRestoresTree(t *testing.T) {
	proj := t.TempDir()
	write(t, filepath.Join(proj, "src", "a.go"), "package a\n")
	write(t, filepath.Join(proj, "src", "sub", "b.txt"), "b\n")
	bak := filepath.Join(t.TempDir(), "bak", "src")

	if err := CopyOut(proj, "src", bak); err != nil {
		t.Fatalf("CopyOut tree: %v", err)
	}
	if got := read(t, filepath.Join(bak, "sub", "b.txt")); got != "b\n" {
		t.Fatalf("树的备份内容 = %q", got)
	}
	if err := os.RemoveAll(filepath.Join(proj, "src")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := CopyIn(proj, "src", bak); err != nil {
		t.Fatalf("CopyIn tree: %v", err)
	}
	if got := read(t, filepath.Join(proj, "src", "a.go")); got != "package a\n" {
		t.Fatalf("恢复后的树 = %q", got)
	}
}

func TestCopyOutRejectsOutsideAndMissing(t *testing.T) {
	proj := t.TempDir()
	if err := CopyOut(proj, "../evil.txt", filepath.Join(t.TempDir(), "x")); !errors.Is(err, ErrOutsideProject) {
		t.Fatalf("越界路径应返回 ErrOutsideProject，实得 %v", err)
	}
	if err := CopyOut(proj, "missing.txt", filepath.Join(t.TempDir(), "x")); !os.IsNotExist(err) {
		t.Fatalf("不存在的源应返回 NotExist，实得 %v", err)
	}
	if err := Remove(proj, "../evil"); !errors.Is(err, ErrOutsideProject) {
		t.Fatalf("Remove 越界应拒绝，实得 %v", err)
	}
}

func TestStatAndRemove(t *testing.T) {
	proj := t.TempDir()
	write(t, filepath.Join(proj, "x.txt"), "x")
	if st, ok := Stat(proj, "x.txt"); !ok || st.IsDir() {
		t.Fatalf("Stat 没找到文件: %+v,%v", st, ok)
	}
	if _, ok := Stat(proj, "nope.txt"); ok {
		t.Fatal("不存在的文件不该被 Stat 找到")
	}
	if err := Remove(proj, "x.txt"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, ok := Stat(proj, "x.txt"); ok {
		t.Fatal("Remove 后文件还在")
	}
}
