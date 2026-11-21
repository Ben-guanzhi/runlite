package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestList(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "src", "main"), 0o755)
	os.WriteFile(filepath.Join(dir, "pom.xml"), []byte("<project/>"), 0o644)
	os.WriteFile(filepath.Join(dir, "src", "main", "App.java"), []byte("class App {}"), 0o644)
	os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755)
	os.WriteFile(filepath.Join(dir, "node_modules", "x.js"), []byte(""), 0o644)

	entries, err := List(dir, "", 2)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name] = true
	}
	if !names["pom.xml"] {
		t.Error("List should include pom.xml")
	}
	if names["node_modules"] {
		t.Error("List should skip node_modules")
	}
}

func TestRead(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "test.txt"), []byte("hello world"), 0o644)
	content, err := Read(dir, "test.txt")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if content != "hello world" {
		t.Fatalf("Read content: got %q want hello world", content)
	}
}

func TestReadOutsideProject(t *testing.T) {
	dir := t.TempDir()
	_, err := Read(dir, "../outside.txt")
	if err == nil {
		t.Fatal("Read outside project should fail")
	}
}

func TestWriteAndRead(t *testing.T) {
	dir := t.TempDir()
	content := "line1\nline2\n"
	if err := Write(dir, "config/app.yaml", content); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := Read(dir, "config/app.yaml")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got != content {
		t.Fatalf("Read: got %q want %q", got, content)
	}
}

func TestWriteOutsideProject(t *testing.T) {
	dir := t.TempDir()
	err := Write(dir, "../evil.txt", "pwned")
	if err == nil {
		t.Fatal("Write outside project should fail")
	}
}

func TestDelete(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "delete.txt"), []byte("x"), 0o644)
	if err := Delete(dir, "delete.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "delete.txt")); !os.IsNotExist(err) {
		t.Fatal("file should be deleted")
	}
}

func TestDeleteOutsideProject(t *testing.T) {
	dir := t.TempDir()
	err := Delete(dir, "../nodelete.txt")
	if err == nil {
		t.Fatal("Delete outside project should fail")
	}
}

func TestIsWithin(t *testing.T) {
	base := filepath.Clean("C:/project")
	if !isWithin(base, "C:/project/sub/file.txt") {
		t.Error("subpath should be within")
	}
	if isWithin(base, "C:/other/file.txt") {
		t.Error("other path should not be within")
	}
	if !isWithin(base, base) {
		t.Error("base itself should be within")
	}
}
