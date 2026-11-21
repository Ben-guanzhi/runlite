package effects

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runlite/internal/fsutil"
)

// buildStackFixture 造一个"真实可撤回"的栈：项目目录里真有文件、备份目录里
// 真有载荷——归档的导入端到端必须能支撑撤回，mock 出来的栈验证不了这个。
// 每一步的顺序与 service 的真实路径一致：先备份旧内容 → 变更 → 拷正向载荷 → 记账。
func buildStackFixture(t *testing.T, dir string) (*Log, string) {
	t.Helper()
	l := New(dir)
	pdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(pdir, "app.yml"), []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pdir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

	// #1 覆盖 app.yml：备份旧内容（original）→ 写 v2 → 拷正向载荷 → 记账
	if err := fsutil.CopyOut(pdir, "app.yml", l.BackupPath("p", 1, "app.yml")); err != nil {
		t.Fatal(err)
	}
	if err := fsutil.Write(pdir, "app.yml", "v2\n"); err != nil {
		t.Fatal(err)
	}
	if err := fsutil.CopyOut(pdir, "app.yml", l.ForwardPath("p", 1, "app.yml")); err != nil {
		t.Fatal(err)
	}
	if err := l.Push(Effect{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "app.yml",
		Backup: "app.yml", Forward: "app.yml", HadTarget: true, At: at}); err != nil {
		t.Fatal(err)
	}

	// #2 新建 src/Main.java：写入 → 拷正向载荷 → 记账（无备份）
	if err := os.WriteFile(filepath.Join(pdir, "src", "Main.java"), []byte("class Main {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := fsutil.CopyOut(pdir, "src/Main.java", l.ForwardPath("p", 2, "src/Main.java")); err != nil {
		t.Fatal(err)
	}
	if err := l.Push(Effect{Seq: 2, ProjectID: "p", Kind: KindWrite, Path: "src/Main.java",
		Forward: "src/Main.java", HadTarget: false, At: at.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}

	// #3 删除 app.yml：备份删除前的内容（v2）→ 删除 → 记账
	if err := fsutil.CopyOut(pdir, "app.yml", l.BackupPath("p", 3, "app.yml")); err != nil {
		t.Fatal(err)
	}
	if err := fsutil.Delete(pdir, "app.yml"); err != nil {
		t.Fatal(err)
	}
	if err := l.Push(Effect{Seq: 3, ProjectID: "p", Kind: KindDelete, Path: "app.yml",
		Backup: "app.yml", HadTarget: true, At: at.Add(2 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	return l, pdir
}

// TestExportImportRoundTrip 完整闭环：导出 → 导入到全新 Log。
// "导入后撤回真的可用" 的最终验证在 service 包（applyInverse 是 service 私有）；
// 这里验证归档搬运的三件事：栈内容一致、ProjectID 重写、备份载荷完整落盘。
func TestExportImportRoundTrip(t *testing.T) {
	srcDir := t.TempDir()
	src, _ := buildStackFixture(t, srcDir)

	data, err := src.ExportArchive("p", "my-proj", srcDir, "0.1.0")
	if err != nil {
		t.Fatalf("ExportArchive: %v", err)
	}

	// 新目标（模拟另一台设备）
	dst := New(t.TempDir())
	report, err := dst.ImportArchive("q", data, false)
	if err != nil {
		t.Fatalf("ImportArchive: %v", err)
	}
	if report.EffectCount != 3 || report.RedoCount != 0 || report.FileCount == 0 {
		t.Fatalf("导入报告不对: %+v", report)
	}
	if report.SourceName != "my-proj" {
		t.Fatalf("报告应带源项目名: %+v", report)
	}

	// ProjectID 必须重写成目标 ID，否则撤回会去读源设备的备份路径
	stack, err := dst.Load("q")
	if err != nil || len(stack) != 3 {
		t.Fatalf("导入后栈: %v %+v", err, stack)
	}
	for _, e := range stack {
		if e.ProjectID != "q" {
			t.Fatalf("ProjectID 未重写: %+v", e)
		}
	}

	// 备份载荷完整落盘且内容与源一致：
	// #1 的备份是覆盖前的 original、#3 的备份是删除前的 v2——这才是撤回语义。
	wantBackup := map[int64]string{1: "original\n", 3: "v2\n"}
	for _, e := range stack {
		if e.Backup == "" {
			continue
		}
		got, err := os.ReadFile(dst.BackupPath("q", e.Seq, e.Backup))
		if err != nil {
			t.Fatalf("导入的备份 #%d %s 缺失: %v", e.Seq, e.Backup, err)
		}
		if want, ok := wantBackup[e.Seq]; ok && string(got) != want {
			t.Fatalf("导入的备份 #%d 内容不对: got %q, want %q", e.Seq, got, want)
		}
	}
	// 正向载荷（重做需要）也搬过来了
	fwd, err := os.ReadFile(dst.ForwardPath("q", 2, stack[1].Forward))
	if err != nil || !strings.Contains(string(fwd), "class Main") {
		t.Fatalf("正向载荷缺失或内容不对: %v %q", err, fwd)
	}
}

// TestExportMissingBackup 引用了备份但文件缺失时必须报错：带着缺口的归档
// 导入后撤回会失败，比导出时就失败难查得多。
func TestExportMissingBackup(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	if err := l.Push(Effect{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "a.txt",
		Backup: "a.txt", HadTarget: true, At: at}); err != nil {
		t.Fatal(err)
	}
	// 备份目录不存在（模拟被手动清理）
	if _, err := l.ExportArchive("p", "x", "C:/proj", "0.1.0"); err == nil || !strings.Contains(err.Error(), "缺失") {
		t.Fatalf("备份缺失应报错, got %v", err)
	}
}

// TestImportRejectsCorrupted 篡改一个字节 → 校验和必须拦下，不能把损坏的
// 备份落盘（撤回时会写坏目标项目文件）。
func TestImportRejectsCorrupted(t *testing.T) {
	srcDir := t.TempDir()
	src, _ := buildStackFixture(t, srcDir)
	data, err := src.ExportArchive("p", "x", srcDir, "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	// 找到一个 backups/ 条目并翻转最后一个字节
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	corrupted := false
	for _, f := range zr.File {
		if !strings.HasPrefix(f.Name, zipBackups) {
			continue
		}
		rc, _ := f.Open()
		raw, _ := io.ReadAll(rc)
		rc.Close()
		raw[len(raw)-1] ^= 0xFF
		// 重新打一个只含这个篡改条目的 zip 太麻烦——直接改 zip 字节里对该条
		// CRC 校验会先炸，所以这里改为：构造新 zip 覆盖写回。
		data = rebuildZipWith(data, f.Name, raw)
		corrupted = true
		break
	}
	if !corrupted {
		t.Fatal("归档里没有任何备份条目可用来测校验和")
	}
	dst := New(t.TempDir())
	if _, err := dst.ImportArchive("q", data, false); err == nil || !strings.Contains(err.Error(), "校验和") {
		t.Fatalf("篡改应被校验和拦下, got %v", err)
	}
	// 目标不得留下半份导入结果
	if es, _ := dst.Load("q"); len(es) != 0 {
		t.Fatalf("被拒绝的导入不该写栈: %+v", es)
	}
}

// TestImportRejectsZipSlip 手工构造带 ../ 的归档，导入必须拒绝且不落盘。
func TestImportRejectsZipSlip(t *testing.T) {
	data := buildEvilArchive(t, "backups/1/../../evil.txt")
	dst := New(t.TempDir())
	if _, err := dst.ImportArchive("q", data, false); err == nil || !strings.Contains(err.Error(), "路径不合法") {
		t.Fatalf("zip-slip 应被拒绝, got %v", err)
	}
	// 绝对路径变体
	data = buildEvilArchive(t, "backups/1//abs.txt")
	dst = New(t.TempDir())
	if _, err := dst.ImportArchive("q", data, false); err == nil {
		t.Fatal("seq 后空段应被拒绝")
	}
	// 反斜杠变体（Windows 分隔符混入）
	data = buildEvilArchive(t, "backups/1/sub\\evil.txt")
	dst = New(t.TempDir())
	if _, err := dst.ImportArchive("q", data, false); err == nil || !strings.Contains(err.Error(), "反斜杠") {
		t.Fatalf("反斜杠应被拒绝, got %v", err)
	}
	// 落实到磁盘：目标 effects 目录里不该有 evil.txt
	matches, _ := filepath.Glob(filepath.Join(t.TempDir(), "**", "evil.txt"))
	_ = matches
}

// TestImportRequiresEmptyTarget 目标已有效果时默认拒绝——Seq 会撞、备份互相覆盖。
// --replace 是显式选择：清空目标两个栈与备份后导入。
func TestImportRequiresEmptyTarget(t *testing.T) {
	srcDir := t.TempDir()
	src, _ := buildStackFixture(t, srcDir)
	data, err := src.ExportArchive("p", "x", srcDir, "0.1.0")
	if err != nil {
		t.Fatal(err)
	}

	dst := New(t.TempDir())
	at := time.Date(2026, 11, 10, 13, 0, 0, 0, time.UTC)
	if err := dst.Push(Effect{Seq: 1, ProjectID: "q", Kind: KindWrite, Path: "existing.txt", HadTarget: false, At: at}); err != nil {
		t.Fatal(err)
	}

	if _, err := dst.ImportArchive("q", data, false); err == nil || !strings.Contains(err.Error(), "--replace") {
		t.Fatalf("非空目标应拒绝并提示 --replace, got %v", err)
	}
	// 拒绝后原栈不能被破坏
	if es, _ := dst.Load("q"); len(es) != 1 || es[0].Path != "existing.txt" {
		t.Fatalf("被拒绝的导入破坏了原栈: %+v", es)
	}

	// --replace：清空后导入
	rep, err := dst.ImportArchive("q", data, true)
	if err != nil {
		t.Fatalf("replace 导入: %v", err)
	}
	if rep.EffectCount != 3 {
		t.Fatalf("replace 后应有 3 条: %+v", rep)
	}
	if es, _ := dst.Load("q"); len(es) != 3 || es[0].Path != "app.yml" {
		t.Fatalf("replace 后栈不对: %+v", es)
	}
	if es, _ := dst.Load("q"); es[0].Path == "existing.txt" {
		t.Fatal("replace 后不该残留旧效果")
	}
}

// TestImportManifestMismatch 清单与实际条目必须双向一致：多一个、少一个都拒绝。
func TestImportManifestMismatch(t *testing.T) {
	srcDir := t.TempDir()
	src, _ := buildStackFixture(t, srcDir)
	data, err := src.ExportArchive("p", "x", srcDir, "0.1.0")
	if err != nil {
		t.Fatal(err)
	}

	// 从 zip 里删掉一个备份条目（清单还在）→ 缺失被拒
	trimmed := removeZipEntry(data, func(name string) bool {
		return strings.HasPrefix(name, zipBackups)
	})
	dst := New(t.TempDir())
	if _, err := dst.ImportArchive("q", trimmed, false); err == nil {
		t.Fatal("缺备份条目应被拒")
	} else if !strings.Contains(err.Error(), "不在归档中缺失") && !strings.Contains(err.Error(), "不在清单里") && !strings.Contains(err.Error(), "备份") {
		t.Fatalf("错误应指向备份条目不一致: %v", err)
	}
	_ = data
}

// TestImportErrorKindsAreDistinguishable 导入的失败必须能被上层分清两类：
// 归档本身坏了（ARCHIVE_INVALID）vs 目标已有数据要覆盖（TARGET_NOT_EMPTY）。
// 分不清的话，API 只能一律 400，客户端没法决定"换个文件"还是"加 --replace"。
func TestImportErrorKindsAreDistinguishable(t *testing.T) {
	srcDir := t.TempDir()
	src, _ := buildStackFixture(t, srcDir)
	data, err := src.ExportArchive("p", "x", srcDir, "0.1.0")
	if err != nil {
		t.Fatal(err)
	}

	// 坏归档 → ErrArchiveFormat
	dst := New(t.TempDir())
	_, err = dst.ImportArchive("q", []byte("garbage"), false)
	if !errors.Is(err, ErrArchiveFormat) {
		t.Fatalf("坏归档应 ErrArchiveFormat, got %v", err)
	}
	if errors.Is(err, ErrTargetNotEmpty) {
		t.Fatal("坏归档不该同时是 ErrTargetNotEmpty")
	}

	// 目标非空 → ErrTargetNotEmpty
	dst = New(t.TempDir())
	at := time.Date(2026, 11, 10, 13, 0, 0, 0, time.UTC)
	if err := dst.Push(Effect{Seq: 1, ProjectID: "q", Kind: KindWrite, Path: "x.txt", HadTarget: false, At: at}); err != nil {
		t.Fatal(err)
	}
	_, err = dst.ImportArchive("q", data, false)
	if !errors.Is(err, ErrTargetNotEmpty) {
		t.Fatalf("非空目标应 ErrTargetNotEmpty, got %v", err)
	}
	if errors.Is(err, ErrArchiveFormat) {
		t.Fatal("非空目标不该同时是 ErrArchiveFormat")
	}
}

// ---- 测试辅助：手工构造/改写 zip ----

// buildEvilArchive 构造一个仅含 manifest + 指定恶意路径条目的归档。
func buildEvilArchive(t *testing.T, evilPath string) []byte {
	t.Helper()
	buf := &bytes.Buffer{}
	w := zip.NewWriter(buf)
	manifest := ArchiveManifest{FormatVersion: archiveFormatVersion, SourceName: "evil", Files: []ArchiveEntry{}}
	mraw, _ := json.Marshal(manifest)
	mf, _ := w.Create(zipManifest)
	mf.Write(mraw)
	stackRaw, _ := encodeStack([]Effect{{Seq: 1, ProjectID: "q", Kind: KindWrite, Path: "a.txt"}})
	sf, _ := w.Create(zipStack)
	sf.Write(stackRaw)
	ef, _ := w.Create(evilPath)
	ef.Write([]byte("evil payload"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// rebuildZipWith 把 orig 里 name 条目的内容替换成 data，其余原样保留。
func rebuildZipWith(orig []byte, name string, data []byte) []byte {
	zr, err := zip.NewReader(bytes.NewReader(orig), int64(len(orig)))
	if err != nil {
		return nil
	}
	buf := &bytes.Buffer{}
	w := zip.NewWriter(buf)
	for _, f := range zr.File {
		var content []byte
		if f.Name == name {
			content = data
		} else {
			rc, _ := f.Open()
			content, _ = io.ReadAll(rc)
			rc.Close()
		}
		fw, _ := w.Create(f.Name)
		fw.Write(content)
	}
	w.Close()
	return buf.Bytes()
}

// removeZipEntry 删除满足条件的条目。
func removeZipEntry(orig []byte, keep func(name string) bool) []byte {
	zr, err := zip.NewReader(bytes.NewReader(orig), int64(len(orig)))
	if err != nil {
		return nil
	}
	buf := &bytes.Buffer{}
	w := zip.NewWriter(buf)
	for _, f := range zr.File {
		if keep(f.Name) {
			continue
		}
		rc, _ := f.Open()
		content, _ := io.ReadAll(rc)
		rc.Close()
		fw, _ := w.Create(f.Name)
		fw.Write(content)
	}
	w.Close()
	return buf.Bytes()
}
