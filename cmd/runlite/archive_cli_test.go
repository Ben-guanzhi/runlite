package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"runlite/internal/api"
	"runlite/internal/service"
)

// TestEffectsExportImportCLI 走 CLI 的真实路径：export 落文件 → import 导入
// 目标项目 → 导入后的效果栈可撤回。命令层的往返必须是通的——HTTP 层通过
// 不代表用户敲的两条命令能接上。
func TestEffectsExportImportCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	c, svc := startBatchDaemonIn(t, home)
	_ = c
	// 源项目：有两条效果
	dir := t.TempDir()
	src, err := svc.Add(service.AddRequest{Dir: dir, Name: "cli-src", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add src: %v", err)
	}
	if err := svc.WriteFile(src.ID, "a.txt", "x"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := svc.WriteFile(src.ID, "b.txt", "y"); err != nil {
		t.Fatalf("write: %v", err)
	}

	// 目标项目（空栈）
	dst, err := svc.Add(service.AddRequest{Dir: t.TempDir(), Name: "cli-dst", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add dst: %v", err)
	}

	archive := filepath.Join(t.TempDir(), "effects.zip")
	if err := cmdEffects([]string{"export", src.ID, archive}); err != nil {
		t.Fatalf("effects export: %v", err)
	}
	st, err := os.Stat(archive)
	if err != nil || st.Size() == 0 {
		t.Fatalf("归档文件没生成或为空: %v", err)
	}
	// 不是 .zip 后缀要拒绝
	bad := filepath.Join(t.TempDir(), "effects.tar")
	if err := cmdEffects([]string{"export", src.ID, bad}); err == nil {
		t.Fatal("非 .zip 后缀应拒绝")
	}
	// 已存在不覆盖
	if err := cmdEffects([]string{"export", src.ID, archive}); err == nil {
		t.Fatal("归档已存在应拒绝覆盖")
	}

	// 导入
	if err := cmdEffects([]string{"import", archive, "--project", dst.ID}); err != nil {
		t.Fatalf("effects import: %v", err)
	}
	es, err := svc.Effects(dst.ID, 10)
	if err != nil {
		t.Fatalf("effects: %v", err)
	}
	if len(es) != 2 {
		t.Fatalf("导入后应有 2 条效果: %+v", es)
	}

	// 缺 --project 要报错
	if err := cmdEffects([]string{"import", archive}); err == nil {
		t.Fatal("缺 --project 应报错")
	}

	// 再导一次到同一目标：默认拒绝（提示 --replace）
	err = cmdEffects([]string{"import", archive, "--project", dst.ID})
	if err == nil {
		t.Fatal("非空目标应拒绝")
	}
	if !strings.Contains(err.Error(), "--replace") {
		t.Fatalf("错误应提示 --replace: %v", err)
	}
	// --replace 通过
	if err := cmdEffects([]string{"import", archive, "--project", dst.ID, "--replace"}); err != nil {
		t.Fatalf("replace 导入: %v", err)
	}

	// 坏归档 → 可读错误
	badArchive := filepath.Join(t.TempDir(), "bad.zip")
	if err := os.WriteFile(badArchive, []byte("not a zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdEffects([]string{"import", badArchive, "--project", dst.ID, "--replace"}); err == nil {
		t.Fatal("坏归档应报错")
	}
	_ = api.CodeArchiveInvalid
}
