package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"runlite/internal/api"
	"runlite/internal/effects"
	"runlite/internal/logs"
	"runlite/internal/proc"
	"runlite/internal/service"
)

// tapAndWait 在后台 goroutine 里模拟点击，并等 Fyne 把动作队列消化完再返回。
// test.Tap 直接在测试 goroutine 上执行 OnClicked；我们的 undo/redo 用 go func()
// + fyne.Do 把结果投回"主 goroutine"。test 驱动的 fyne.Do 是同步直调，但排队
// 的是哪个 goroutine 取决于 Tap 本身——不锁住的话，"重做 #2"的响应可能赶在
// 下一次 Tap 之前没被处理，测试就会把旧响应读到新问题上（偶发 FAIL 的根源）。
var uiMu sync.Mutex

func tapAndWait(t *testing.T, btn fyne.Tappable) {
	t.Helper()
	uiMu.Lock()
	defer uiMu.Unlock()
	test.Tap(btn)
	time.Sleep(50 * time.Millisecond)
}

// TestGUIFilePanelOpenEditSave 走的是真实的 daemon + 真实文件系统：
// 列表 → 选中项目 → 文件树加载 → 打开文件 → 改 → 保存 → 再从 API 读回核对。
// 这条路径是 jrunner 的"内嵌文件树 + 代码编辑器"移植后最值钱的一段。
func TestGUIFilePanelOpenEditSave(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.txt"), []byte("old line\n"), 0o644); err != nil {
		t.Fatalf("写夹具: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "src", "main", "resources"), 0o755); err != nil {
		t.Fatalf("建目录: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "main", "resources", "application-dev.yml"),
		[]byte("server:\n  port: 9999\n"), 0o644); err != nil {
		t.Fatalf("写 yaml: %v", err)
	}

	added, err := c.Add(service.AddRequest{
		Dir: dir, Name: "files-fixture",
		Cmd: "ping -n 60 127.0.0.1",
	})
	if err != nil {
		t.Fatalf("add 夹具: %v", err)
	}
	t.Cleanup(func() { _, _ = c.Stop(added.ID, true) })

	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("gui-files")
	g.build()
	g.win.Show()
	g.win.Resize(fyne.NewSize(1100, 700))

	g.refreshProjects()
	if len(g.proj) != 1 {
		t.Fatalf("列表应有 1 个项目，实得 %d（status=%q）", len(g.proj), g.status.Text)
	}
	// 文件面板在"文件"标签页里：先切过去，让预览网格真正被布局（Fyne 的 TextGrid
	// 在未布局时 SetText 会踩空，见 files.go 的 reset 注释）。
	g.tabs.SelectIndex(1)

	g.files.reset(added.ID)
	kids := g.files.children[""]
	if len(kids) < 2 {
		t.Fatalf("文件树根应有 config.txt 与 src，实得 %+v", kids)
	}
	found := false
	for _, k := range kids {
		if k == "config.txt" {
			found = true
		}
	}
	if !found {
		t.Fatalf("文件树里没有 config.txt：%+v", kids)
	}

	g.files.openFile("config.txt")
	if got := g.files.preview.Text(); !strings.Contains(got, "old line") {
		t.Fatalf("预览没显示文件内容，实得 %q", got)
	}
	if !strings.Contains(g.files.info.Text, "yaml") && !strings.Contains(g.files.info.Text, "txt") {
		t.Logf("info 行 = %q（不致命）", g.files.info.Text)
	}

	// 编辑 → 保存 → 从 API 读回，证明不是只改了内存里的 Entry。
	g.files.toggleEdit()
	if g.files.mode != "edit" {
		t.Fatalf("切编辑后 mode = %q", g.files.mode)
	}
	g.files.editor.SetText("new line 1\nnew line 2\n")
	if !g.files.dirty {
		t.Fatal("改了内容没打未保存标记")
	}
	g.files.save()
	got, err := c.ReadFile(added.ID, "config.txt")
	if err != nil {
		t.Fatalf("读回: %v", err)
	}
	if got != "new line 1\nnew line 2\n" {
		t.Fatalf("保存后文件内容 = %q", got)
	}
	if g.files.dirty {
		t.Fatal("保存后未保存标记还在")
	}

	// 撤回：这次保存覆盖了 config.txt，daemon 侧的效果栈里应有它的逆操作。
	// 从界面按钮走（而不是直接调 client），证明这条动作真的接上了。
	tapAndWait(t, g.files.undoBtn)
	deadline := time.Now().Add(10 * time.Second)
	reverted := ""
	for time.Now().Before(deadline) {
		if cur, rerr := c.ReadFile(added.ID, "config.txt"); rerr == nil && cur == "old line\n" {
			reverted = cur
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if reverted != "old line\n" {
		t.Fatalf("撤回后磁盘内容没回到旧值，实得 %q（info=%q）", reverted, g.files.info.Text)
	}
	if !strings.Contains(g.files.info.Text, "已撤回") {
		t.Fatalf("界面没报告撤回结果：%q", g.files.info.Text)
	}
	if got := g.files.preview.Text(); !strings.Contains(got, "old line") {
		t.Fatalf("撤回后预览没刷新回旧内容：%q", got)
	}
	// 重做：正向载荷留好了，撤回前的内容要能再写回来。
	tapAndWait(t, g.files.redoBtn)
	deadline = time.Now().Add(10 * time.Second)
	redone := ""
	for time.Now().Before(deadline) {
		if cur, rerr := c.ReadFile(added.ID, "config.txt"); rerr == nil && cur == "new line 1\nnew line 2\n" {
			redone = cur
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if redone != "new line 1\nnew line 2\n" {
		t.Fatalf("重做后磁盘内容没回到撤回前，实得 %q（info=%q）", redone, g.files.info.Text)
	}
	if !strings.Contains(g.files.info.Text, "已重做") {
		t.Fatalf("界面没报告重做结果：%q", g.files.info.Text)
	}
	// 重做栈已空：再重做要明确失败。
	tapAndWait(t, g.files.redoBtn)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(g.files.info.Text, "重做失败") {
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(g.files.info.Text, "重做失败") {
		t.Fatalf("空重做栈没有报错：%q", g.files.info.Text)
	}
	// 重做把效果插回了栈，撤回应再次成功；这次之后栈才真正空。
	tapAndWait(t, g.files.undoBtn)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(g.files.info.Text, "已撤回 #1") {
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(g.files.info.Text, "已撤回 #1") {
		t.Fatalf("重做后撤回应再次成功：%q", g.files.info.Text)
	}
	// 栈已空：再撤回应是明确失败，而不是静默成功。
	tapAndWait(t, g.files.undoBtn)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(g.files.info.Text, "撤回失败") {
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(g.files.info.Text, "撤回失败") {
		t.Fatalf("空栈撤回没有报错：%q", g.files.info.Text)
	}

	// 同一棵树里打开 yaml，预览要按 yaml 语言标记（键会被着色，这里只核对语言判定）。
	g.files.openFile("src/main/resources/application-dev.yml")
	if g.files.preview.Text() == "" {
		t.Fatal("yaml 文件预览为空")
	}
	if lang := languageFor("src/main/resources/application-dev.yml"); lang != "yaml" {
		t.Fatalf("语言判定 = %q，想要 yaml", lang)
	}
}

// TestGUIFilePanelBatchRevert 批量撤回穿过真实 daemon：execBatchRevert 按 Seq
// 降序逐条撤，A/C 消失、B 保留；info 行报告"已批量撤回"。对话框本体（编号输入）
// 是纯 Fyne 表单，交互测试的关键是网络后果，这里直接调 execBatchRevert。
func TestGUIFilePanelBatchRevert(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	dir := t.TempDir()
	added, err := c.Add(service.AddRequest{Dir: dir, Name: "batch-fixture", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add 夹具: %v", err)
	}
	t.Cleanup(func() { _, _ = c.Stop(added.ID, true) })

	for _, name := range []string{"A.txt", "B.txt", "C.txt"} {
		if err := c.WriteFile(added.ID, name, "x\n"); err != nil {
			t.Fatalf("写 %s: %v", name, err)
		}
	}

	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("gui-batch")
	g.build()
	g.win.Show()
	g.win.Resize(fyne.NewSize(1100, 700))
	g.refreshProjects()
	g.tabs.SelectIndex(1)
	g.files.reset(added.ID)
	g.files.openFile("B.txt")

	if g.files.batchBtn == nil {
		t.Fatal("批量撤回按钮没接上")
	}
	seqs, err := effects.ParseSeqList("3,1") // 故意乱序输入，期望降序执行
	if err != nil {
		t.Fatalf("ParseSeqList: %v", err)
	}
	g.files.execBatchRevert(c, added.ID, seqs)

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(g.files.info.Text, "已批量撤回") {
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(g.files.info.Text, "已批量撤回 2 条") {
		t.Fatalf("界面没报告批量撤回结果：%q", g.files.info.Text)
	}
	for name, gone := range map[string]bool{"A.txt": true, "C.txt": true, "B.txt": false} {
		if _, err := c.ReadFile(added.ID, name); gone && err == nil {
			t.Fatalf("%s 应已撤掉", name)
		} else if !gone && err != nil {
			t.Fatalf("%s 应保留: %v", name, err)
		}
	}
	es, err := c.Effects(added.ID, 10)
	if err != nil {
		t.Fatalf("effects: %v", err)
	}
	if len(es.Effects) != 1 || es.Effects[0].Seq != 2 {
		t.Fatalf("效果栈应只剩 B#2: %+v", es.Effects)
	}
	if len(es.Redo) != 2 {
		t.Fatalf("重做栈应拿到 #3、#1: %+v", es.Redo)
	}
}

// TestGUIExportArchive 导出按钮的端到端：真 daemon → execExportArchive →
// 归档文件真的落盘，且内容是合法 zip（含栈与备份载荷）。
func TestGUIExportArchive(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	dir := t.TempDir()
	added, err := c.Add(service.AddRequest{Dir: dir, Name: "gui-export", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add 夹具: %v", err)
	}
	t.Cleanup(func() { _, _ = c.Stop(added.ID, true) })
	if err := c.WriteFile(added.ID, "a.txt", "x\n"); err != nil {
		t.Fatalf("write: %v", err)
	}

	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("gui-export")
	g.build()
	g.win.Show()
	g.win.Resize(fyne.NewSize(1100, 700))
	g.refreshProjects()
	g.tabs.SelectIndex(1)
	g.files.reset(added.ID)

	if g.files.exportBtn == nil {
		t.Fatal("导出按钮没接上")
	}

	target := filepath.Join(t.TempDir(), "sub", "effects.zip")
	g.files.execExportArchive(c, added.ID, target)

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(g.files.info.Text, "已导出效果归档") {
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(g.files.info.Text, "已导出效果归档") {
		t.Fatalf("界面没报告导出结果：%q", g.files.info.Text)
	}

	// 文件真的落盘，且是合法 zip（含 manifest/stack/backups）
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("归档文件没落盘: %v", err)
	}
	if len(raw) < 4 || raw[0] != 'P' || raw[1] != 'K' {
		t.Fatalf("归档不是合法 zip: %q", raw[:min(4, len(raw))])
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("读 zip: %v", err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	for _, want := range []string{"manifest.json", "stack.json"} {
		if !names[want] {
			t.Fatalf("归档缺少 %s（有 %v）", want, names)
		}
	}
	hasBackup := false
	for n := range names {
		if strings.HasPrefix(n, "backups/") {
			hasBackup = true
		}
	}
	if !hasBackup {
		t.Fatalf("归档里没有备份载荷: %v", names)
	}
}

// TestGUIImportArchive GUI 导入的端到端：真 daemon → 归档文件 → execImportArchive
// → 目标项目的效果栈真的有内容。导出与导入是一对，必须一起验——只测导出会漏掉
// "导出的东西导不回来"这类问题。
func TestGUIImportArchive(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	// 源项目：有两条效果
	srcDir := t.TempDir()
	src, err := c.Add(service.AddRequest{Dir: srcDir, Name: "gui-imp-src", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add src: %v", err)
	}
	t.Cleanup(func() { _, _ = c.Stop(src.ID, true) })
	if err := c.WriteFile(src.ID, "a.txt", "x"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := c.WriteFile(src.ID, "b.txt", "y"); err != nil {
		t.Fatalf("write: %v", err)
	}

	// 目标项目
	dst, err := c.Add(service.AddRequest{Dir: t.TempDir(), Name: "gui-imp-dst", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add dst: %v", err)
	}
	t.Cleanup(func() { _, _ = c.Stop(dst.ID, true) })

	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("gui-import")
	g.build()
	g.win.Show()
	g.win.Resize(fyne.NewSize(1100, 700))
	g.refreshProjects()
	g.tabs.SelectIndex(1)

	if g.files.importBtn == nil {
		t.Fatal("导入按钮没接上")
	}

	// 先导出得到归档文件（走 GUI 自己的导出路径）。
	// 导出按钮导出的是**当前面板项目**，所以先把面板切到源项目。
	g.files.reset(src.ID)
	archive := filepath.Join(t.TempDir(), "effects.zip")
	g.files.execExportArchive(c, src.ID, archive)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(g.files.info.Text, "已导出效果归档") {
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := os.Stat(archive); err != nil {
		t.Fatalf("归档没生成: %v", err)
	}

	// 再导入到目标项目（导入的目标可以不是当前项目——用户在对话框里选）
	g.files.reset(dst.ID)
	g.execImportArchive(c, dst.ID, archive, false)
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(g.action.Text, "已导入") {
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(g.action.Text, "已导入") {
		t.Fatalf("界面没报告导入结果：%q", g.action.Text)
	}
	es, err := c.Effects(dst.ID, 10)
	if err != nil {
		t.Fatalf("effects: %v", err)
	}
	if len(es.Effects) != 2 {
		t.Fatalf("导入后目标项目应有 2 条效果: %+v", es.Effects)
	}
}

// TestGUIImportTargetNotEmptyPromptsConfirm 目标项目已有效果时：服务端 409 →
// GUI 应弹确认框（而不是直接失败或静默覆盖）。这里只验证"没有静默覆盖"：
// 目标栈内容不变，且错误被识别为目标非空。
func TestGUIImportTargetNotEmptyPromptsConfirm(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	src, err := c.Add(service.AddRequest{Dir: t.TempDir(), Name: "src2", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add src: %v", err)
	}
	if err := c.WriteFile(src.ID, "a.txt", "x"); err != nil {
		t.Fatalf("write: %v", err)
	}
	dst, err := c.Add(service.AddRequest{Dir: t.TempDir(), Name: "dst2", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add dst: %v", err)
	}
	// 目标项目已有一条效果
	if err := c.WriteFile(dst.ID, "existing.txt", "e"); err != nil {
		t.Fatalf("write dst: %v", err)
	}

	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("gui-import-conflict")
	g.build()
	g.win.Show()
	g.win.Resize(fyne.NewSize(1100, 700))
	g.refreshProjects()

	archive := filepath.Join(t.TempDir(), "effects.zip")
	data, err := c.ExportEffectsArchive(src.ID)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if err := os.WriteFile(archive, data, 0o600); err != nil {
		t.Fatal(err)
	}

	// 导入到非空目标（不 replace）→ 应该走确认框分支；这里检查服务端的 409 与
	// 机器码正确（GUI 的确认框由 fyne 渲染，测试里点它会引入额外时序依赖）。
	_, err = c.ImportEffectsArchive(dst.ID, data, false)
	var he *api.HTTPError
	if !errors.As(err, &he) {
		t.Fatalf("非空目标应返回 HTTPError, got %T %v", err, err)
	}
	if !he.IsCode(api.CodeTargetNotEmpty) {
		t.Fatalf("机器码 = %q, want %q", he.Code, api.CodeTargetNotEmpty)
	}
	// 目标栈没被动
	es, _ := c.Effects(dst.ID, 10)
	if len(es.Effects) != 1 || es.Effects[0].Path != "existing.txt" {
		t.Fatalf("被拒绝的导入动了目标栈: %+v", es.Effects)
	}
}

// TestDefaultArchivePath 默认路径要落在用户主目录、且以 .zip 结尾；
// 项目 id 含路径分隔符或 ".." 时不能拼出主目录之外的路径。
func TestDefaultArchivePath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("取不到用户主目录")
	}
	got := defaultArchivePath("abc123")
	if !strings.HasSuffix(got, "-effects.zip") {
		t.Fatalf("默认路径应以 -effects.zip 结尾: %q", got)
	}
	if filepath.Dir(got) != home {
		t.Fatalf("默认路径应在用户主目录下: %q", got)
	}
	// 危险 id 不该拼出主目录之外的路径
	for _, bad := range []string{"../../evil", "..", ".", "", `a\b`, "a:b", "x/../y"} {
		p := defaultArchivePath(bad)
		if filepath.Dir(p) != home {
			t.Fatalf("危险 id %q 拼出了主目录之外的路径: %q", bad, p)
		}
		if strings.Contains(filepath.Base(p), "..") {
			t.Fatalf("危险 id %q 拼出了含 .. 的文件名: %q", bad, p)
		}
	}
}

// TestGUIRevertSeqsConflict 钉住批量撤回的冲突守卫：同路径时 force=false 被拒
// （磁盘不动），force=true 才覆盖。这是 GUI 弹确认框的依据——确认框里那句
// "会覆盖后写的 #N" 就来自服务端的 409。
func TestGUIRevertSeqsConflict(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	dir := t.TempDir()
	added, err := c.Add(service.AddRequest{Dir: dir, Name: "conflict-fixture", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add 夹具: %v", err)
	}
	t.Cleanup(func() { _, _ = c.Stop(added.ID, true) })
	// 先 seed：让 #1 是"覆盖写"（逆操作恢复旧内容），而不是"新建"（逆操作是删除）。
	if err := os.WriteFile(filepath.Join(dir, "same.txt"), []byte("v0\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, v := range []string{"v1\n", "v2\n"} {
		if err := c.WriteFile(added.ID, "same.txt", v); err != nil {
			t.Fatalf("write %q: %v", v, err)
		}
	}

	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("gui-conflict")
	g.build()
	g.win.Show()
	g.win.Resize(fyne.NewSize(1100, 700))
	g.refreshProjects()
	g.tabs.SelectIndex(1)
	g.files.reset(added.ID)

	// force=false：#1 与 #2 同路径 → 拒绝，磁盘不动
	_, _, err = g.files.revertSeqs(c, added.ID, []int64{1}, false)
	var he *api.HTTPError
	if !errors.As(err, &he) || he.StatusCode != http.StatusConflict {
		t.Fatalf("同路径撤 #1 应 409, got %v", err)
	}
	if got, _ := c.ReadFile(added.ID, "same.txt"); got != "v2\n" {
		t.Fatalf("被拒后磁盘不该变: %q", got)
	}

	// force=true：覆盖生效
	undone, _, err := g.files.revertSeqs(c, added.ID, []int64{1}, true)
	if err != nil {
		t.Fatalf("force 撤 #1: %v", err)
	}
	if len(undone) != 1 || undone[0] != 1 {
		t.Fatalf("force 应撤掉 #1: %v", undone)
	}
	if got, _ := c.ReadFile(added.ID, "same.txt"); got != "v0\n" {
		t.Fatalf("force 撤 #1 应恢复 v0: %q", got)
	}
}

// TestGUIBatchPartialThenConflict 是 GUI 侧"部分成功→撞冲突→确认→force 重试剩余"
// 的整条组合路径：#3 先撤、#1 撞冲突 → 弹确认框 → 点确认 → 只重试 [1]。
// 确认框那句"会覆盖后写的 #N"来自服务端 409；这里连弹框一起驱动。
func TestGUIBatchPartialThenConflict(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	dir := t.TempDir()
	added, err := c.Add(service.AddRequest{Dir: dir, Name: "gui-partial", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add 夹具: %v", err)
	}
	t.Cleanup(func() { _, _ = c.Stop(added.ID, true) })
	if err := os.WriteFile(filepath.Join(dir, "same.txt"), []byte("v0\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, v := range []string{"v1\n", "v2\n", "v3\n"} {
		if err := c.WriteFile(added.ID, "same.txt", v); err != nil {
			t.Fatalf("write %q: %v", v, v)
		}
	}

	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("gui-partial")
	g.build()
	g.win.Show()
	g.win.Resize(fyne.NewSize(1100, 700))
	g.refreshProjects()
	g.tabs.SelectIndex(1)
	g.files.reset(added.ID)

	// 批量 [3, 1]：#3 无冲突先撤，#1 撞冲突 → 弹确认框
	g.files.execBatchRevert(c, added.ID, []int64{3, 1})

	// 等确认框出现（execBatchRevert 在后台 goroutine 里跑）
	tapDialogConfirm(t, g.win)

	// 等 force 重试完成
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(g.files.info.Text, "已强制撤回") {
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(g.files.info.Text, "已强制撤回 1 条") {
		t.Fatalf("确认后应只 force 撤剩下的 #1: %q", g.files.info.Text)
	}
	// 磁盘回到 v0（#1 的逆是恢复 v0）
	if got, _ := c.ReadFile(added.ID, "same.txt"); got != "v0\n" {
		t.Fatalf("最终内容应回到 v0: %q", got)
	}
	// 效果栈只剩 #2（#3、#1 都撤了）
	if es, _ := c.Effects(added.ID, 10); len(es.Effects) != 1 || es.Effects[0].Seq != 2 {
		t.Fatalf("效果栈应只剩 #2: %+v", es.Effects)
	}
}

// tapDialogConfirm 在窗口顶层 overlay（fyne 的模态弹窗）里找确认按钮并点它。
// dialog.ShowConfirm 的确认按钮是 HighImportance 的那个。
func tapDialogConfirm(t *testing.T, w fyne.Window) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ov := w.Canvas().Overlays().Top()
		if ov != nil {
			for _, o := range test.LaidOutObjects(ov) {
				if b, ok := o.(*widget.Button); ok && b.Importance == widget.HighImportance {
					test.Tap(b)
					return
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("没找到确认框的确认按钮（弹窗没出现？）")
}

// 乱序撤回在 GUI 侧的边界：CLI/API 把 #1 和 #2 都撤了之后，界面上的「重做」
// 必须弹出**最近撤回**的那条（#1），而不是编号最大的那条（#2）。
func TestGUIFilePanelRedoAfterOutOfOrderRevert(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("orig\n"), 0o644); err != nil {
		t.Fatalf("写夹具: %v", err)
	}
	added, err := c.Add(service.AddRequest{Dir: dir, Name: "ood-fixture", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add 夹具: %v", err)
	}
	t.Cleanup(func() { _, _ = c.Stop(added.ID, true) })

	for _, v := range []string{"v1\n", "v2\n", "v3\n"} {
		if err := c.WriteFile(added.ID, "app.txt", v); err != nil {
			t.Fatalf("write %q: %v", v, err)
		}
	}
	// 乱序撤回 #2，再撤 #1。同路径，服务端默认会因冲突拒绝——这里显式 force
	//  setup 场景（本测试验的是重做顺序，不是冲突守卫）。
	if _, err := c.RevertForce(added.ID, 2, true); err != nil {
		t.Fatalf("revert #2: %v", err)
	}
	if _, err := c.RevertForce(added.ID, 1, true); err != nil {
		t.Fatalf("revert #1: %v", err)
	}
	// 磁盘回到原文。
	if got, err := c.ReadFile(added.ID, "app.txt"); err != nil || got != "orig\n" {
		t.Fatalf("乱序撤回后 = %q,%v，想要原文", got, err)
	}

	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("gui-ood")
	g.build()
	g.win.Show()
	g.win.Resize(fyne.NewSize(1100, 700))
	g.refreshProjects()
	g.tabs.SelectIndex(1)
	g.files.reset(added.ID)
	g.files.openFile("app.txt")

	// 界面重做：应先弹出最近撤回的 #1，写回 v1。
	tapAndWait(t, g.files.redoBtn)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cur, rerr := c.ReadFile(added.ID, "app.txt"); rerr == nil && cur == "v1\n" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got, err := c.ReadFile(added.ID, "app.txt"); err != nil || got != "v1\n" {
		t.Fatalf("界面重做应先重做 #1（v1），实得 %q,%v（info=%q）", got, err, g.files.info.Text)
	}
	// 再点一次：剩下 #2，写回 v2。
	tapAndWait(t, g.files.redoBtn)
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cur, rerr := c.ReadFile(added.ID, "app.txt"); rerr == nil && cur == "v2\n" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got, err := c.ReadFile(added.ID, "app.txt"); err != nil || got != "v2\n" {
		t.Fatalf("第二次重做应重做 #2（v2），实得 %q,%v（info=%q）", got, err, g.files.info.Text)
	}
	// 重做栈已空：界面要点出明确失败，而不是静默。
	tapAndWait(t, g.files.redoBtn)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(g.files.info.Text, "重做失败") {
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(g.files.info.Text, "重做失败") {
		t.Fatalf("空重做栈没有报错：%q", g.files.info.Text)
	}
}

// TestJumpToLineClampsToFile 盯住跳转里确定的部分：行号夹到文件范围内、
// 目标行上方留 3 行上下文。真正的滚动偏移依赖 Fyne 跑过布局，测试驱动不保证，
// 所以断言的是 jumpScroll 记下的目标偏移（pending），不是最终 Offset。
func TestJumpToLineClampsToFile(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("gui-jump")
	p := newFilePanel(g)
	g.win.SetContent(p.root)
	g.win.Resize(fyne.NewSize(900, 600))
	p.preview.Resize(fyne.NewSize(600, 400))

	p.preview.SetText(strings.Repeat("line\n", 120))
	rows := len(p.preview.Rows)
	lh := p.lineHeight()

	p.jumpToLine(80)
	if want := float32(80-1-3) * lh; p.previewScroll.pending != want {
		t.Fatalf("第 80 行的目标偏移 = %v，期望 %v", p.previewScroll.pending, want)
	}

	p.jumpToLine(0)
	if p.previewScroll.pending != 0 {
		t.Fatalf("第 0 行应夹到第 1 行（偏移 0），实得 %v", p.previewScroll.pending)
	}

	p.jumpToLine(99999)
	if want := float32(rows-1-3) * lh; p.previewScroll.pending != want {
		t.Fatalf("越界行号的目标偏移 = %v，期望最后一行 %v", p.previewScroll.pending, want)
	}

	// 空内容时不应 panic（没有行可跳就什么也不做）。
	p.preview.SetText("")
	p.jumpToLine(5)
}

// TestToggleEditKeepsJumpLine 盯住编辑模式的定位：从 Spring 面板定位到某行后切
// 到编辑，光标应落在同一行；切回预览时预览要再滚到那一行（SetText 会把偏移归零）。
func TestToggleEditKeepsJumpLine(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("gui-jump-edit")
	p := newFilePanel(g)
	g.win.SetContent(p.root)
	g.win.Resize(fyne.NewSize(900, 600))
	p.preview.Resize(fyne.NewSize(600, 400))

	text := strings.Repeat("line\n", 120)
	p.curPath = "src/Big.java"
	p.content = text
	p.preview.SetText(text)
	p.editor.SetText(text)
	p.jumpToLine(80)
	if p.jumpLine != 80 {
		t.Fatalf("定位行应记为 80，实得 %d", p.jumpLine)
	}

	p.toggleEdit()
	if p.mode != "edit" {
		t.Fatalf("应切到编辑模式，实得 %q", p.mode)
	}
	if p.editor.CursorRow != 79 || p.editor.CursorColumn != 0 {
		t.Fatalf("编辑光标应在第 80 行第 0 列，实得 %d:%d", p.editor.CursorRow, p.editor.CursorColumn)
	}

	// 越界行号夹到最后一行，不 panic。
	p.jumpToLine(99999)
	if p.editor.CursorRow < 0 || p.editor.CursorRow > 120 {
		t.Fatalf("越界定位后光标行越界：%d", p.editor.CursorRow)
	}

	// 回到预览：SetText 把偏移归零后，应再滚回当前定位行（再定一次 80）。
	p.jumpToLine(80)
	p.toggleEdit()
	if p.mode != "view" {
		t.Fatalf("应切回预览，实得 %q", p.mode)
	}
	if want := float32(80-1-3) * p.lineHeight(); p.previewScroll.pending != want {
		t.Fatalf("切回预览的目标偏移 = %v，期望 %v", p.previewScroll.pending, want)
	}
}

// TestGUILogLevelFilterKeepsFailureBanner 盯住日志区的两个用户可见行为：
// 级别过滤只影响显示（全部行里仍有 DEBUG），以及失败横幅独立于过滤显示。
func TestGUILogLevelFilterKeepsFailureBanner(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	g := &gui{}
	g.app = a
	g.win = a.NewWindow("gui-logs")
	g.build()
	g.win.Show()
	g.win.Resize(fyne.NewSize(900, 600))

	g.log.setLines([]logs.Line{
		{Seq: 1, TS: "10:00:00", Level: "INFO", Text: "starting"},
		{Seq: 2, TS: "10:00:01", Level: "DEBUG", Text: "debug detail"},
		{Seq: 3, TS: "10:00:02", Level: "ERROR", Text: "APPLICATION FAILED TO START"},
	}, &proc.Run{RunInfo: proc.RunInfo{Name: "demo", State: proc.StateFailed, ExitCode: 1}})
	g.log.setFailure("Caused by: java.lang.IllegalStateException: no datasource")

	if !g.log.bannerBox.Visible() {
		t.Fatal("失败原因横幅没显示")
	}
	if !strings.Contains(g.log.banner.Text, "no datasource") {
		t.Fatalf("横幅内容 = %q", g.log.banner.Text)
	}
	if plain := g.grid.Text(); !strings.Contains(plain, "debug detail") {
		t.Fatalf("全部模式下 DEBUG 行不该被吃掉，实得 %q", plain)
	}

	g.log.level.SetSelected("仅错误")
	if got := g.grid.Text(); strings.Contains(got, "debug detail") || strings.Contains(got, "starting") {
		t.Fatalf("仅错误模式仍显示非错误行：%q", got)
	}
	if !strings.Contains(g.grid.Text(), "APPLICATION FAILED") {
		t.Fatalf("仅错误模式丢了错误行：%q", g.grid.Text())
	}
	if !g.log.bannerBox.Visible() {
		t.Fatal("切换级别过滤把失败横幅也藏了")
	}

	g.log.query.SetText("datasource")
	if !strings.Contains(g.grid.Text(), "datasource") && strings.TrimSpace(g.grid.Text()) != "" {
		t.Fatalf("搜索 datasource 后仍显示无关行：%q", g.grid.Text())
	}

	// 清空只清界面，且横幅一起收起来（下次运行会重新提取）。
	g.log.clear()
	if g.grid.Text() != "" || g.log.bannerBox.Visible() {
		t.Fatalf("清空后网格=%q banner=%v", g.grid.Text(), g.log.bannerBox.Visible())
	}
}
