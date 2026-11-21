package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"runlite/internal/api"
	"runlite/internal/config"
	"runlite/internal/service"
)

// startInProcessDaemon 在测试进程内起一个真实 daemon（不走 runlite.exe），
// 与 gui 包的同名助手同构。TUI 的 /effects /revert /redo 只有穿过真实服务层
// 才算验证过：mock 掉 client 的话，撤回到底有没有改磁盘就没人保证了。
func startInProcessDaemon(t *testing.T, home string) *config.DaemonInfo {
	t.Helper()
	svc, err := service.New(config.For(home))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	token := api.NewToken()
	srv := api.New(svc, token)
	port, err := srv.Listen(0)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	info := &config.DaemonInfo{
		PID: os.Getpid(), Port: port, Token: token,
		Exe: svc.Executable(), Started: time.Now().Format(time.RFC3339),
	}
	if err := config.WriteDaemonInfo(config.For(home).Daemon, info); err != nil {
		t.Fatalf("写 daemon.json: %v", err)
	}
	go srv.Serve()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		svc.Close() // 兜底结束夹具进程，别把 ping 留在机器上
	})
	return info
}

// TestTUIEffectsUndoRedoE2E 走完整一条撤回/重做链：
//
//	写文件 -> 效果栈出现 #1 -> z 撤回 -> 文件被删 + 重做栈出现 #1
//	       -> y 重做 -> 文件与内容都回来 + 重做栈清空。
//
// 这条链是 GUI 文件面板那套"可撤回效果"的 TUI 对应物，所以必须验磁盘状态，
// 不能只验界面文案。
func TestTUIEffectsUndoRedoE2E(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	dir := t.TempDir()
	added, err := c.Add(service.AddRequest{Dir: dir, Name: "eff-fixture", Cmd: "ping -n 20 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	t.Cleanup(func() { _, _ = c.Stop(added.ID, true) })

	// 服务层会把这次写入记成一条写效果，逆操作是"删掉新文件"。
	if err := c.WriteFile(added.ID, "notes.txt", "v1\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "notes.txt")); err != nil || strings.TrimSpace(string(b)) != "v1" {
		t.Fatalf("夹具写入失败: %v %q", err, b)
	}

	m := NewModel()
	m.client = c
	m.projMap = map[string]api.ProjectView{added.ID: {ID: added.ID, Name: added.Name}}
	m.selID = added.ID
	m.rightTab = tabEffects

	// 拉取效果栈
	res := m.fetchEffectsCmd()()
	mm, ok := res.(Msg)
	if !ok || mm.err != nil {
		t.Fatalf("拉取效果栈失败: %+v", res)
	}
	if _, cmd := m.Update(mm); cmd != nil {
		t.Fatal("拉取效果栈不应再产生命令")
	}
	if len(m.effects.Effects) != 1 || m.effects.Effects[0].Path != "notes.txt" {
		t.Fatalf("效果栈不符: %+v", m.effects.Effects)
	}

	// z：LIFO 撤回栈顶写效果 -> 新文件被删除，重做栈入栈
	send(t, m, runes("z"))
	if !strings.Contains(m.actionMsg, "已撤回") {
		t.Fatalf("撤回提示不符: %q", m.actionMsg)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes.txt")); !os.IsNotExist(err) {
		t.Fatalf("撤回写效果应删除新文件, err=%v", err)
	}
	if len(m.effects.Effects) != 0 {
		t.Fatalf("撤回后效果栈应空: %+v", m.effects.Effects)
	}
	if len(m.effects.Redo) != 1 {
		t.Fatalf("撤回后重做栈应有 1 条: %+v", m.effects.Redo)
	}

	// y：重做刚撤回的写效果 -> 文件与内容都回来，重做栈清空
	send(t, m, runes("y"))
	if !strings.Contains(m.actionMsg, "已重做") {
		t.Fatalf("重做提示不符: %q", m.actionMsg)
	}
	b, err := os.ReadFile(filepath.Join(dir, "notes.txt"))
	if err != nil {
		t.Fatalf("重做应把文件写回: %v", err)
	}
	if strings.TrimSpace(string(b)) != "v1" {
		t.Fatalf("重做内容不符: %q", b)
	}
	if len(m.effects.Redo) != 0 {
		t.Fatalf("重做后重做栈应空: %+v", m.effects.Redo)
	}
	if len(m.effects.Effects) != 1 {
		t.Fatalf("重做后效果栈应恢复 1 条: %+v", m.effects.Effects)
	}

	// 空重做栈再按 y：不能崩，要给出可读的失败提示
	send(t, m, runes("y"))
	if !strings.Contains(m.actionMsg, "重做失败") {
		t.Fatalf("空重做栈应给出可读失败提示, got %q", m.actionMsg)
	}

	// 效果页渲染要带上这条效果
	if got := m.effectsView(); !strings.Contains(got, "notes.txt") {
		t.Fatalf("效果页未渲染出效果: %q", got)
	}
}

// TestTUIOutOfOrderRevertE2E 是乱序撤回（z 只能撤栈顶，这里撤中间的旧效果）：
//
//	写 A.txt(#1) -> 写 B.txt(#2)，栈是 [B#2, A#1]
//	按 j 选中第 2 行（A#1），enter 撤掉它
//	期望：A.txt 被删、B.txt 原样保留、效果栈只剩 B#2、重做栈拿到 A#1。
//
// 乱序撤回不保证回到"效果发生前"的整体状态（论文里只有逆序撤回能保证），
// 所以这里同时断言磁盘与两个栈，避免只验界面文案而漏掉真实后果。
func TestTUIOutOfOrderRevertE2E(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	dir := t.TempDir()
	added, err := c.Add(service.AddRequest{Dir: dir, Name: "ooo-fixture", Cmd: "ping -n 20 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	t.Cleanup(func() { _, _ = c.Stop(added.ID, true) })

	// 必须按固定顺序写：Go 的 map 迭代顺序随机，而效果 Seq 按写入先后分配，
	// 顺序一变栈里的路径就换了位置，测试会随机失败。
	for _, fc := range []struct{ name, content string }{
		{"A.txt", "A1\n"},
		{"B.txt", "B1\n"},
	} {
		if err := c.WriteFile(added.ID, fc.name, fc.content); err != nil {
			t.Fatalf("写 %s: %v", fc.name, err)
		}
	}

	m := NewModel()
	m.client = c
	m.projMap = map[string]api.ProjectView{added.ID: {ID: added.ID, Name: added.Name}}
	m.selID = added.ID
	m.rightTab = tabEffects

	res := m.fetchEffectsCmd()()
	mm, ok := res.(Msg)
	if !ok || mm.err != nil {
		t.Fatalf("拉取效果栈失败: %+v", res)
	}
	m.Update(mm)
	// 最近在前：#2 B.txt, #1 A.txt
	if len(m.effects.Effects) != 2 || m.effects.Effects[0].Seq != 2 || m.effects.Effects[1].Seq != 1 {
		t.Fatalf("效果栈顺序不符: %+v", m.effects.Effects)
	}

	// j 选中第二行（A#1），enter 乱序撤回
	send(t, m, runes("j"))
	if m.effCursor != 1 {
		t.Fatalf("按 j 应选中第 1 行, got %d", m.effCursor)
	}
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.actionMsg, "已乱序撤回") || !strings.Contains(m.actionMsg, "#1") {
		t.Fatalf("乱序撤回提示不符: %q", m.actionMsg)
	}
	if _, err := os.Stat(filepath.Join(dir, "A.txt")); !os.IsNotExist(err) {
		t.Fatalf("撤掉 A#1 应删除 A.txt, err=%v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "B.txt")); err != nil || strings.TrimSpace(string(b)) != "B1" {
		t.Fatalf("B.txt 不该被动到: %v %q", err, b)
	}
	if len(m.effects.Effects) != 1 || m.effects.Effects[0].Seq != 2 {
		t.Fatalf("撤回后效果栈应只剩 B#2: %+v", m.effects.Effects)
	}
	if len(m.effects.Redo) != 1 || m.effects.Redo[0].Seq != 1 {
		t.Fatalf("重做栈应拿到 A#1: %+v", m.effects.Redo)
	}

	// 选中行夹回合法范围（栈变短了）
	if m.effCursor != 0 {
		t.Fatalf("撤回后选中行应夹到 0, got %d", m.effCursor)
	}
	// 效果页渲染里 A#1 已从效果栈消失
	if got := m.effectsView(); strings.Contains(got, "> #1") {
		t.Fatalf("效果页不应再显示选中的 #1:\n%s", got)
	}
}

// TestTUIOutOfOrderRevertSamePathClobbers 钉住乱序撤回的已知限制：
// 对**同一个文件**的多次写入，撤掉较旧的那条时，它的逆操作是"恢复当时的旧内容"，
// 会把较新那条写下去的内容覆盖掉。
//
//	文件 = v1
//	写 same.txt = v2  → #1（备份 v1）
//	写 same.txt = v3  → #2（备份 v2）
//	乱序撤回 #1 → 逆操作把 same.txt 恢复成 v1，**v3 丢失**；#2 仍在栈里。
//
// 这是有意的取舍（论文里只有 LIFO 撤回能保证精确，见 service.RevertAt 的注释），
// 所以这里把"实际行为"写成断言：将来若改成不覆盖/报错，这个测试必须跟着改，
// 而不是让限制悄悄消失。
func TestTUIOutOfOrderRevertSamePathClobbers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "same.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("写初始文件: %v", err)
	}
	added, err := c.Add(service.AddRequest{Dir: dir, Name: "same-path-fixture", Cmd: "ping -n 20 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	t.Cleanup(func() { _, _ = c.Stop(added.ID, true) })

	// 两次写入同一个文件：#1 v1→v2，#2 v2→v3
	if err := c.WriteFile(added.ID, "same.txt", "v2\n"); err != nil {
		t.Fatalf("写 v2: %v", err)
	}
	if err := c.WriteFile(added.ID, "same.txt", "v3\n"); err != nil {
		t.Fatalf("写 v3: %v", err)
	}

	m := NewModel()
	m.client = c
	m.projMap = map[string]api.ProjectView{added.ID: {ID: added.ID, Name: added.Name}}
	m.selID = added.ID
	m.rightTab = tabEffects

	res := m.fetchEffectsCmd()()
	mm, ok := res.(Msg)
	if !ok || mm.err != nil {
		t.Fatalf("拉取效果栈失败: %+v", res)
	}
	m.Update(mm)
	if len(m.effects.Effects) != 2 || m.effects.Effects[0].Seq != 2 || m.effects.Effects[1].Seq != 1 {
		t.Fatalf("效果栈应为 [#2 v3, #1 v2]: %+v", m.effects.Effects)
	}

	// j 选中第二行（#1），enter 乱序撤回。同路径会撞冲突 → 先被拒，再按一次强制。
	send(t, m, runes("j"))
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.effPending == nil {
		t.Fatalf("同路径乱序撤回应先被拒并进入待确认态，actionMsg=%q", m.actionMsg)
	}
	if !strings.Contains(m.actionMsg, "再按一次 enter") {
		t.Fatalf("冲突提示应引导二次确认: %q", m.actionMsg)
	}
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.actionMsg, "已乱序撤回") || !strings.Contains(m.actionMsg, "#1") {
		t.Fatalf("二次确认后应强制撤回: %q", m.actionMsg)
	}
	if m.effPending != nil {
		t.Fatalf("强制撤回后 pending 应清掉")
	}

	// 已知限制：#1 的逆操作恢复的是 v1，v3 被覆盖
	b, err := os.ReadFile(filepath.Join(dir, "same.txt"))
	if err != nil {
		t.Fatalf("读 same.txt: %v", err)
	}
	if strings.TrimSpace(string(b)) != "v1" {
		t.Fatalf("乱序撤回 #1 应恢复 v1（覆盖掉 #2 的 v3），got %q", b)
	}
	// #2 仍在效果栈，#1 进了重做栈
	if len(m.effects.Effects) != 1 || m.effects.Effects[0].Seq != 2 {
		t.Fatalf("撤回后效果栈应只剩 #2: %+v", m.effects.Effects)
	}
	if len(m.effects.Redo) != 1 || m.effects.Redo[0].Seq != 1 {
		t.Fatalf("重做栈应拿到 #1: %+v", m.effects.Redo)
	}
}

// TestTUIBatchRevertSelectedE2E 覆盖"一次撤多条"：全选后取消中间一条，
// 再按 enter 批量撤回其余两条。这是 z 只能逐条 LIFO 补不上的能力。
//
//	写 A(#1) -> B(#2) -> C(#3)，栈是 [C#3, B#2, A#1]
//	X 全选 -> j 到 B -> x 取消 #2 -> enter
//	期望：A、C 被撤掉，B 原样保留；效果栈只剩 B#2；重做栈拿到 #3、#1；
//	勾选被清空（不会重复撤同一批）。
func TestTUIBatchRevertSelectedE2E(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	dir := t.TempDir()
	added, err := c.Add(service.AddRequest{Dir: dir, Name: "batch-fixture", Cmd: "ping -n 20 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	t.Cleanup(func() { _, _ = c.Stop(added.ID, true) })

	for _, name := range []string{"A.txt", "B.txt", "C.txt"} {
		if err := c.WriteFile(added.ID, name, "x\n"); err != nil {
			t.Fatalf("写 %s: %v", name, err)
		}
	}

	m := NewModel()
	m.client = c
	m.projMap = map[string]api.ProjectView{added.ID: {ID: added.ID, Name: added.Name}}
	m.selID = added.ID
	m.rightTab = tabEffects

	res := m.fetchEffectsCmd()()
	mm, ok := res.(Msg)
	if !ok || mm.err != nil {
		t.Fatalf("拉取效果栈失败: %+v", res)
	}
	m.Update(mm)
	if len(m.effects.Effects) != 3 {
		t.Fatalf("应有 3 条效果: %+v", m.effects.Effects)
	}

	// X 全选 3 条
	send(t, m, runes("X"))
	if len(m.effSel) != 3 {
		t.Fatalf("X 应全选 3 条: %v", m.effSel)
	}
	// j 移到第 2 行（B#2），x 取消它
	send(t, m, runes("j"))
	if m.effCursor != 1 {
		t.Fatalf("j 应移到第 1 行, got %d", m.effCursor)
	}
	send(t, m, runes("x"))
	if len(m.effSel) != 2 {
		t.Fatalf("取消后应剩 2 条勾选: %v", m.effSel)
	}

	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.actionMsg, "已批量撤回 2 条") {
		t.Fatalf("批量撤回提示不符: %q", m.actionMsg)
	}
	// A、C 被撤，B 保留
	for name, gone := range map[string]bool{"A.txt": true, "C.txt": true, "B.txt": false} {
		_, err := os.Stat(filepath.Join(dir, name))
		if gone && !os.IsNotExist(err) {
			t.Fatalf("撤掉的 %s 应不存在, err=%v", name, err)
		}
		if !gone && err != nil {
			t.Fatalf("B.txt 应原样保留: %v", err)
		}
	}
	// 效果栈只剩 B#2
	if len(m.effects.Effects) != 1 || m.effects.Effects[0].Seq != 2 {
		t.Fatalf("批量撤回后效果栈应只剩 B#2: %+v", m.effects.Effects)
	}
	// 重做栈拿到 #3、#1
	redoSeqs := map[int64]bool{}
	for _, e := range m.effects.Redo {
		redoSeqs[e.Seq] = true
	}
	if !redoSeqs[1] || !redoSeqs[3] || len(redoSeqs) != 2 {
		t.Fatalf("重做栈应拿到 #1、#3: %+v", m.effects.Redo)
	}
	// 勾选清空，避免重复撤回
	if len(m.effSel) != 0 {
		t.Fatalf("批量撤回后应清空勾选: %v", m.effSel)
	}
}

// TestTUIBatchPartialThenConflict 钉住"部分成功后撞冲突"的重试路径：
// 同路径三次写，只勾 #3 与 #1（#2 不勾）。降序撤时 #3 先成功，#1 因 #2 还在
// 同路径上撞冲突——待确认的强制撤回必须只带**剩下没撤的 [1]**，
// 否则二次确认会对着已撤掉的 #3 报错。
func TestTUIBatchPartialThenConflict(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	info := startInProcessDaemon(t, home)
	c := api.NewClient(info)

	dir := t.TempDir()
	added, err := c.Add(service.AddRequest{Dir: dir, Name: "partial-fixture", Cmd: "ping -n 20 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	t.Cleanup(func() { _, _ = c.Stop(added.ID, true) })

	if err := os.WriteFile(filepath.Join(dir, "same.txt"), []byte("v0\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, v := range []string{"v1\n", "v2\n", "v3\n"} {
		if err := c.WriteFile(added.ID, "same.txt", v); err != nil {
			t.Fatalf("write %q: %v", v, err)
		}
	}

	m := NewModel()
	m.client = c
	m.projMap = map[string]api.ProjectView{added.ID: {ID: added.ID, Name: added.Name}}
	m.selID = added.ID
	m.rightTab = tabEffects

	res := m.fetchEffectsCmd()()
	mm, ok := res.(Msg)
	if !ok || mm.err != nil {
		t.Fatalf("拉取效果栈失败: %+v", res)
	}
	m.Update(mm)

	// 勾 #3（第 0 行）与 #1（第 2 行），跳过 #2
	send(t, m, runes("x")) // #3
	send(t, m, runes("j"))
	send(t, m, runes("j")) // 第 2 行 = #1
	send(t, m, runes("x"))
	if len(m.effSel) != 2 {
		t.Fatalf("应勾 2 条: %v", m.effSel)
	}

	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.effPending == nil {
		t.Fatalf("#1 撞冲突应进入待确认态, actionMsg=%q", m.actionMsg)
	}
	if len(m.effPending.seqs) != 1 || m.effPending.seqs[0] != 1 {
		t.Fatalf("待确认的强制撤回应只带剩下的 [1]，got %v", m.effPending.seqs)
	}
	// #3 已真的撤掉（从 daemon 读，m.effects 在冲突路径上没刷新）
	if es, _ := c.Effects(added.ID, 10); len(es.Effects) != 2 {
		t.Fatalf("#3 撤掉后栈里应剩 2 条: %+v", es.Effects)
	}
	if got, _ := c.ReadFile(added.ID, "same.txt"); got != "v2\n" {
		t.Fatalf("撤 #3 后内容应是 v2: %q", got)
	}

	// 二次确认：force 撤剩下的 #1（勾选的 2 条里只剩这 1 条，所以文案是"批量撤回 1 条"）
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.actionMsg, "[1]") {
		t.Fatalf("二次确认后应撤掉 #1: %q", m.actionMsg)
	}
	if m.effPending != nil {
		t.Fatalf("强制撤回后 pending 应清掉")
	}
	if got, _ := c.ReadFile(added.ID, "same.txt"); got != "v0\n" {
		t.Fatalf("最终内容应回到 v0: %q", got)
	}
}
