package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"runlite/internal/config"
)

// TestEffectsArchiveEnablesRevert 是归档的最终价值验证：
// 设备 A 上产生效果 → 导出 → 设备 B 上导入（全新 effects 目录）→
// 撤回 #3 用的就是**导入来的备份**，落盘内容正确。
// effects 包自己的 RoundTrip 测试验不了这一步——applyInverse 是 service 私有。
func TestEffectsArchiveEnablesRevert(t *testing.T) {
	// 设备 A
	svcA, err := New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New A: %v", err)
	}
	pdirA := t.TempDir()
	if err := os.WriteFile(filepath.Join(pdirA, "app.yml"), []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pa, err := svcA.Add(AddRequest{Dir: pdirA, Name: "export-fixture", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	// #1 覆盖（备份 original）、#2 删除（备份 v2）——两条都有备份载荷
	if err := svcA.WriteFile(pa.ID, "app.yml", "v2\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := svcA.DeleteFile(pa.ID, "app.yml"); err != nil {
		t.Fatalf("delete: %v", err)
	}

	data, err := svcA.ExportEffects(pa.ID, "test")
	if err != nil {
		t.Fatalf("ExportEffects: %v", err)
	}

	// 设备 B：全新 daemon、全新 effects 目录；项目目录也不同（路径不同是常态）
	svcB, err := New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New B: %v", err)
	}
	pdirB := t.TempDir()
	if err := os.MkdirAll(pdirB, 0o755); err != nil {
		t.Fatal(err)
	}
	// 目标项目已注册但效果栈为空（用户先 add 再 import）
	pb, err := svcB.Add(AddRequest{Dir: pdirB, Name: "import-fixture", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add B: %v", err)
	}

	rep, err := svcB.ImportEffects(pb.ID, data, false)
	if err != nil {
		t.Fatalf("ImportEffects: %v", err)
	}
	if rep.EffectCount != 2 || rep.RedoCount != 0 {
		t.Fatalf("导入报告: %+v", rep)
	}

	// 撤回 #2（删除的逆 = 放回备份 v2）。备份来自归档，不是本机原有的。
	e, remained, err := svcB.RevertLast(pb.ID)
	if err != nil {
		t.Fatalf("导入后撤回: %v", err)
	}
	if e.Seq != 2 || remained != 1 {
		t.Fatalf("撤回应命中 #2, got %+v 剩 %d", e, remained)
	}
	got, err := os.ReadFile(filepath.Join(pdirB, "app.yml"))
	if err != nil || string(got) != "v2\n" {
		t.Fatalf("撤回后 app.yml = %q,%v，想要 v2", got, err)
	}

	// 再撤 #1（覆盖的逆 = 恢复 original）。#2 已撤进重做栈，#1 无冲突。
	if _, _, err := svcB.RevertAt(pb.ID, 1, false); err != nil {
		t.Fatalf("乱序撤 #1: %v", err)
	}
	got, err = os.ReadFile(filepath.Join(pdirB, "app.yml"))
	if err != nil || string(got) != "original\n" {
		t.Fatalf("撤回 #1 后 app.yml = %q,%v，想要 original", got, err)
	}
	// 重做 #1（恢复 v2）——正向载荷也来自归档
	if _, _, err := svcB.Redo(pb.ID); err != nil {
		t.Fatalf("重做 #1: %v", err)
	}
	got, err = os.ReadFile(filepath.Join(pdirB, "app.yml"))
	if err != nil || string(got) != "v2\n" {
		t.Fatalf("重做 #1 后 app.yml = %q,%v，想要 v2", got, err)
	}
}

// TestImportConflictIsReported 目标非空时导入被拒，错误可读、原数据不动。
func TestImportConflictIsReported(t *testing.T) {
	svcA, err := New(config.For(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	pa, err := svcA.Add(AddRequest{Dir: t.TempDir(), Name: "a", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svcA.WriteFile(pa.ID, "x.txt", "x"); err != nil {
		t.Fatal(err)
	}
	data, err := svcA.ExportEffects(pa.ID, "test")
	if err != nil {
		t.Fatal(err)
	}

	svcB, err := New(config.For(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	pb, err := svcB.Add(AddRequest{Dir: t.TempDir(), Name: "b", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svcB.WriteFile(pb.ID, "y.txt", "y"); err != nil {
		t.Fatal(err)
	}

	_, err = svcB.ImportEffects(pb.ID, data, false)
	if err == nil || !strings.Contains(err.Error(), "--replace") {
		t.Fatalf("非空目标应拒绝并提示 --replace, got %v", err)
	}
	// 原栈不能被破坏
	es, _ := svcB.Effects(pb.ID, 10)
	if len(es) != 1 || es[0].Path != "y.txt" {
		t.Fatalf("被拒的导入破坏了原栈: %+v", es)
	}
	// --replace 走通
	rep, err := svcB.ImportEffects(pb.ID, data, true)
	if err != nil {
		t.Fatalf("replace 导入: %v", err)
	}
	if rep.Replaced != true || rep.EffectCount != 1 {
		t.Fatalf("replace 报告: %+v", rep)
	}
	es, _ = svcB.Effects(pb.ID, 10)
	if len(es) != 1 || es[0].Path != "x.txt" {
		t.Fatalf("replace 后应是归档里的 x.txt: %+v", es)
	}
}
