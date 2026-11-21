package effects

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDecodeStackV0LegacyArray v0 裸数组（历史格式）必须还能读。
// 这是"兼容读取"的核心：老用户升级后第一次打开项目不能报错、不能丢栈。
func TestDecodeStackV0LegacyArray(t *testing.T) {
	raw := `[{"seq":1,"projectId":"p","kind":"write","path":"a.txt","hadTarget":false,"at":"2026-01-01T00:00:00Z"}]`
	es, err := decodeStack([]byte(raw))
	if err != nil {
		t.Fatalf("v0 裸数组解析失败: %v", err)
	}
	if len(es) != 1 || es[0].Seq != 1 || es[0].Path != "a.txt" {
		t.Fatalf("v0 内容不对: %+v", es)
	}
	// 带空白的裸数组也要认（历史文件可能是 MarshalIndent 写的）
	es, err = decodeStack([]byte("\n  " + raw + "\n"))
	if err != nil || len(es) != 1 {
		t.Fatalf("带空白的 v0 应能读: %v %+v", err, es)
	}
}

// TestDecodeStackV1Envelope v1 信封正常读取。
func TestDecodeStackV1Envelope(t *testing.T) {
	raw := `{"schemaVersion":1,"effects":[{"seq":2,"projectId":"p","kind":"delete","path":"b.txt","hadTarget":true,"at":"2026-01-01T00:00:00Z"}]}`
	es, err := decodeStack([]byte(raw))
	if err != nil {
		t.Fatalf("v1 信封解析失败: %v", err)
	}
	if len(es) != 1 || es[0].Seq != 2 || es[0].Kind != KindDelete {
		t.Fatalf("v1 内容不对: %+v", es)
	}
}

// TestDecodeStackRejectsFutureVersion 未来版本必须明确拒绝，不能静默当成 v0
// 或空栈——否则新程序写的数据会被老程序读成"没有效果"然后覆盖写坏。
func TestDecodeStackRejectsFutureVersion(t *testing.T) {
	_, err := decodeStack([]byte(`{"schemaVersion":999,"effects":[]}`))
	if err == nil || !strings.Contains(err.Error(), "v999") {
		t.Fatalf("未来版本应报可读的错误, got %v", err)
	}
	// 负版本号也拒绝
	if _, err := decodeStack([]byte(`{"schemaVersion":-1,"effects":[]}`)); err == nil {
		t.Fatal("负版本号应拒绝")
	}
}

// TestDecodeStackCorrupt 坏 JSON / 空内容 / 非数组非对象都要给明确错误或空。
func TestDecodeStackCorrupt(t *testing.T) {
	if es, err := decodeStack(nil); err != nil || es != nil {
		t.Fatalf("空内容应返回 nil,nil: %v %+v", err, es)
	}
	if es, err := decodeStack([]byte("   \n")); err != nil || es != nil {
		t.Fatalf("纯空白应返回 nil,nil: %v %+v", err, es)
	}
	for _, bad := range []string{
		`{not json`,
		`[not json`,
		`"just a string"`,
	} {
		if _, err := decodeStack([]byte(bad)); err == nil {
			t.Errorf("坏输入 %q 应报错", bad)
		}
	}
}

// TestEncodeDecodeRoundTrip v1 写入 → 读回，内容完全一致（含时间、布尔、可选字段）。
func TestEncodeDecodeRoundTrip(t *testing.T) {
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	in := []Effect{
		{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "a.txt", Backup: "a.txt", Forward: "a.txt", HadTarget: true, At: at},
		{Seq: 2, ProjectID: "p", Kind: KindDelete, Path: "dir", Backup: "dir", HadTarget: true, At: at.Add(time.Second)},
	}
	raw, err := encodeStack(in)
	if err != nil {
		t.Fatalf("encodeStack: %v", err)
	}
	out, err := decodeStack(raw)
	if err != nil {
		t.Fatalf("decodeStack: %v", err)
	}
	if len(out) != len(in) {
		t.Fatalf("长度 = %d, want %d", len(out), len(in))
	}
	for i := range in {
		if out[i].Seq != in[i].Seq || out[i].Path != in[i].Path || out[i].Kind != in[i].Kind ||
			out[i].Backup != in[i].Backup || out[i].Forward != in[i].Forward ||
			out[i].HadTarget != in[i].HadTarget || !out[i].At.Equal(in[i].At) {
			t.Errorf("第 %d 条往返不一致:\n in=%+v\nout=%+v", i, in[i], out[i])
		}
	}
	// 信封里确实带版本
	var env map[string]any
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("解析信封: %v", err)
	}
	if env["schemaVersion"] != float64(currentSchemaVersion) {
		t.Fatalf("信封缺 schemaVersion: %v", env)
	}
}

// TestAutoUpgradeOnWrite 是"新写入自动升级"的端到端验证：
// 手工放一份 v0 裸数组 → Load 读到 → 任何一次 saveLocked（这里用 Push 触发）
// → 落盘变成 v1 信封 → 再次读取仍得到相同内容。用户不需要手动迁移。
func TestAutoUpgradeOnWrite(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	legacy := []Effect{{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "old.txt", HadTarget: false, At: at}}
	raw, _ := json.Marshal(legacy) // v0 裸数组
	if err := os.WriteFile(l.file("p"), raw, 0o600); err != nil {
		t.Fatalf("写 v0 文件: %v", err)
	}

	// 第一次读：走 v0 分支
	got, err := l.Load("p")
	if err != nil || len(got) != 1 || got[0].Path != "old.txt" {
		t.Fatalf("v0 读取失败: %v %+v", err, got)
	}

	// Push 一条新效果，触发写回
	if err := l.Push(Effect{Seq: 2, ProjectID: "p", Kind: KindWrite, Path: "new.txt", At: at.Add(time.Second)}); err != nil {
		t.Fatalf("Push: %v", err)
	}

	// 落盘必须是 v1 信封
	onDisk, err := os.ReadFile(l.file("p"))
	if err != nil {
		t.Fatalf("读回文件: %v", err)
	}
	var env stackEnvelope
	if err := json.Unmarshal(onDisk, &env); err != nil {
		t.Fatalf("落盘不是合法信封: %v (%s)", err, onDisk)
	}
	if env.SchemaVersion != currentSchemaVersion {
		t.Fatalf("落盘版本 = %d, want %d", env.SchemaVersion, currentSchemaVersion)
	}

	// 内容：老条目还在，新条目也在
	after, err := l.Load("p")
	if err != nil {
		t.Fatalf("升级后读取失败: %v", err)
	}
	if len(after) != 2 || after[0].Path != "old.txt" || after[1].Path != "new.txt" {
		t.Fatalf("升级后内容不对: %+v", after)
	}
	// 再触发一次写（幂等：版本不会变、不会重复升级）
	if err := l.Push(Effect{Seq: 3, ProjectID: "p", Kind: KindWrite, Path: "third.txt", At: at.Add(2 * time.Second)}); err != nil {
		t.Fatalf("第二次 Push: %v", err)
	}
	onDisk2, _ := os.ReadFile(l.file("p"))
	var env2 stackEnvelope
	_ = json.Unmarshal(onDisk2, &env2)
	if env2.SchemaVersion != currentSchemaVersion || len(env2.Effects) != 3 {
		t.Fatalf("二次写入不稳定: %+v", env2)
	}
}

// TestRedoStackAlsoVersioned 重做栈同样走信封，且 v0 兼容——否则撤回后重做
// 会读到空栈，用户会以为重做能力丢了。
func TestRedoStackAlsoVersioned(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

	legacyRedo := []Effect{{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "a.txt", HadTarget: true, At: at}}
	raw, _ := json.Marshal(legacyRedo)
	if err := os.WriteFile(filepath.Join(dir, "p.redo.json"), raw, 0o600); err != nil {
		t.Fatalf("写 v0 redo: %v", err)
	}
	got, err := l.RedoList("p", 0)
	if err != nil || len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("v0 redo 读取失败: %v %+v", err, got)
	}

	// PushRedo 触发写回 → 升级为 v1
	if err := l.PushRedo(Effect{Seq: 2, ProjectID: "p", Kind: KindWrite, Path: "b.txt", At: at}); err != nil {
		t.Fatalf("PushRedo: %v", err)
	}
	onDisk, _ := os.ReadFile(filepath.Join(dir, "p.redo.json"))
	var env stackEnvelope
	if err := json.Unmarshal(onDisk, &env); err != nil || env.SchemaVersion != currentSchemaVersion {
		t.Fatalf("redo 落盘不是 v1 信封: %v (%s)", err, onDisk)
	}
	after, _ := l.RedoList("p", 0)
	if len(after) != 2 {
		t.Fatalf("redo 升级后应 2 条: %+v", after)
	}
}
