package main

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"runlite/internal/api"
	"runlite/internal/config"
	"runlite/internal/effects"
)

// TestEffectsTabWiring 锁住第 4 个标签页与撤回/重做/选行键：这是 TUI 对齐 GUI
// 撤回能力的全部入口，漏一个键就意味着用户按了没反应。
func TestEffectsTabWiring(t *testing.T) {
	if len(tabNames) != 4 {
		t.Fatalf("标签页应为 4 个，got %d (%v)", len(tabNames), tabNames)
	}
	if tabNames[tabEffects] != "效果" {
		t.Fatalf("tabEffects 应指向“效果”，got %q", tabNames[tabEffects])
	}
	dk := defaultKeys()
	for action, keys := range map[string][]string{
		"undo":         {"z"},
		"redo":         {"y"},
		"effUp":        {"k"},
		"effDown":      {"j"},
		"effRevert":    {"enter"},
		"effToggle":    {"x"},
		"effSelectAll": {"X"},
		"effFilter":    {"f"},
	} {
		for _, k := range keys {
			if !dk.is(action, k) {
				t.Fatalf("默认按键表缺少 %s=%s", action, k)
			}
		}
	}
}

// TestEffectsViewPlaceholders 区分"没连接"、"没选中"和"还没加载"三种空态，
// 它们在界面上必须长得不一样，否则用户不知道该做什么。
func TestEffectsViewPlaceholders(t *testing.T) {
	m := NewModel()
	if got := m.effectsView(); !strings.Contains(got, "尚未连接") {
		t.Fatalf("无 client 应提示未连接, got %q", got)
	}
	m.client = &api.Client{}
	if got := m.effectsView(); !strings.Contains(got, "请先选择") {
		t.Fatalf("无选中应提示先选择, got %q", got)
	}
	m.projMap = map[string]api.ProjectView{"p": {ID: "p"}}
	m.selID = "p"
	if got := m.effectsView(); !strings.Contains(got, "还没") && !strings.Contains(got, "刷新") {
		t.Fatalf("未加载应提示会自动刷新, got %q", got)
	}
}

// TestEffectsViewRendersStacks 覆盖两个栈的渲染：效果栈按 Seq 倒序、重做栈
// 按撤回次序，写/删标签和时间都要出现；选中行带 > 标记，重做栈不参与选择。
func TestEffectsViewRendersStacks(t *testing.T) {
	at := time.Now().Truncate(time.Second)
	m := NewModel()
	m.client = &api.Client{}
	m.projMap = map[string]api.ProjectView{"p": {ID: "p"}}
	m.selID = "p"
	m.effects = &api.EffectsResponse{
		Effects: []effects.Effect{
			{Seq: 3, Kind: effects.KindWrite, Path: "src/A.java", At: at},
			{Seq: 1, Kind: effects.KindDelete, Path: "old/B.txt", At: at},
		},
		Redo: []effects.Effect{
			{Seq: 2, Kind: effects.KindWrite, Path: "c.txt", At: at},
		},
	}
	got := m.effectsView()
	for _, want := range []string{
		"> [ ] #3", "写", "src/A.java",
		"  [ ] #1", "删", "old/B.txt",
		"#2", "重做栈", "c.txt",
		"批量撤回",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("效果页缺少 %q:\n%s", want, got)
		}
	}
}

func TestEffectKindText(t *testing.T) {
	if got := effectKindText(effects.KindWrite); got != "写" {
		t.Fatalf("KindWrite -> %q, want 写", got)
	}
	if got := effectKindText(effects.KindDelete); got != "删" {
		t.Fatalf("KindDelete -> %q, want 删", got)
	}
	if got := effectKindText(effects.Kind("weird")); got != "weird" {
		t.Fatalf("未知 Kind 应原样返回, got %q", got)
	}
}

// TestWriteEffectStackEmpty 空栈不能渲染成一片空白：否则用户无法区分"没有效果"
// 和"还没拉到"。
func TestWriteEffectStackEmpty(t *testing.T) {
	var b strings.Builder
	writeEffectStack(&b, "效果栈", nil, -1, nil, nil)
	if got := b.String(); !strings.Contains(got, "(空)") || !strings.Contains(got, "效果栈") {
		t.Fatalf("空栈应渲染占位符, got %q", got)
	}
}

// TestMoveEffectCursor 选中行必须夹在 [0, len-1]：越界不 panic，空栈给提示。
func TestMoveEffectCursor(t *testing.T) {
	m := NewModel()
	if cmd := m.moveEffectCursor(1); cmd != nil {
		t.Fatal("空栈移动不应产生命令")
	}
	if !strings.Contains(m.actionMsg, "空") {
		t.Fatalf("空栈移动应给提示, got %q", m.actionMsg)
	}
	m.effects = &api.EffectsResponse{Effects: []effects.Effect{
		{Seq: 1}, {Seq: 2}, {Seq: 3},
	}}
	m.moveEffectCursor(-1) // 已在 0，夹住
	if m.effCursor != 0 {
		t.Fatalf("负方向越界应夹到 0, got %d", m.effCursor)
	}
	m.moveEffectCursor(99) // 正方向越界，夹到末尾
	if m.effCursor != 2 {
		t.Fatalf("正方向越界应夹到 %d, got %d", 2, m.effCursor)
	}
	m.moveEffectCursor(-1)
	if m.effCursor != 1 {
		t.Fatalf("回退一行应到 1, got %d", m.effCursor)
	}
}

// TestEffCursorClampedOnFetch 拉回的栈变短后，选中行不能悬在已不存在的那一行上。
func TestEffCursorClampedOnFetch(t *testing.T) {
	m := NewModel()
	m.effects = &api.EffectsResponse{Effects: []effects.Effect{
		{Seq: 1}, {Seq: 2}, {Seq: 3},
	}}
	m.effCursor = 2
	send(t, m, Msg{eff: &api.EffectsResponse{Effects: []effects.Effect{{Seq: 7}}}})
	if m.effCursor != 0 {
		t.Fatalf("栈变短后选中行应夹到 0, got %d", m.effCursor)
	}
}

// TestRevertAtCursorGuards 乱序撤回的三道闸：没连接、空栈、光标越界。
func TestRevertAtCursorGuards(t *testing.T) {
	m := NewModel()
	m.rightTab = tabEffects
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.actionMsg, "尚未连接") {
		t.Fatalf("无 client 应提示未连接, got %q", m.actionMsg)
	}

	m.client = &api.Client{}
	m.projMap = map[string]api.ProjectView{"p": {ID: "p"}}
	m.selID = "p"
	m.rightTab = tabEffects
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.actionMsg, "空") {
		t.Fatalf("空效果栈应提示为空, got %q", m.actionMsg)
	}

	m.effects = &api.EffectsResponse{Effects: []effects.Effect{{Seq: 5}}}
	m.effCursor = 3 // 越界
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.actionMsg, "选中") {
		t.Fatalf("光标越界应提示先选中, got %q", m.actionMsg)
	}
}

// TestEffKeysOnlyOnEffectsTab j/k 在别的标签页必须继续走列表，不能被效果页抢走。
func TestEffKeysOnlyOnEffectsTab(t *testing.T) {
	m := NewModel()
	m.client = &api.Client{}
	m.projMap = map[string]api.ProjectView{"p": {ID: "p"}}
	m.selID = "p"
	m.effects = &api.EffectsResponse{Effects: []effects.Effect{{Seq: 1}, {Seq: 2}}}
	m.rightTab = 0 // 日志页
	send(t, m, runes("j"))
	if m.effCursor != 0 {
		t.Fatalf("日志页按 j 不应移动效果光标, got %d", m.effCursor)
	}
	m.rightTab = tabEffects
	send(t, m, runes("j"))
	if m.effCursor != 1 {
		t.Fatalf("效果页按 j 应移到第 1 行, got %d", m.effCursor)
	}
}

// TestUndoRedoKeysNoClientNote 无 client 时按撤回/重做键要给出可读提示，
// 而不是静默成功（那会让用户以为撤回生效了）。
func TestUndoRedoKeysNoClientNote(t *testing.T) {
	for _, key := range []string{"z", "y"} {
		m := NewModel()
		send(t, m, runes(key))
		if !strings.Contains(m.actionMsg, "尚未连接") {
			t.Fatalf("按 %q 应提示未连接, got %q", key, m.actionMsg)
		}
	}
}

// TestUndoRedoSelectGuard 选中项不在列表里时不能对着空 ID 发请求。
func TestUndoRedoSelectGuard(t *testing.T) {
	m := NewModel()
	m.client = &api.Client{}
	m.projMap = map[string]api.ProjectView{"x": {ID: "x"}}
	m.selID = "missing"
	send(t, m, runes("z"))
	if !strings.Contains(m.actionMsg, "请先选择") {
		t.Fatalf("z 键无效选中应提示先选择, got %q", m.actionMsg)
	}
	m.actionMsg = ""
	send(t, m, runes("y"))
	if !strings.Contains(m.actionMsg, "请先选择") {
		t.Fatalf("y 键无效选中应提示先选择, got %q", m.actionMsg)
	}
}

// TestToggleEffectAtCursor 勾选/取消当前行，以及"先选行再勾"的越界保护。
func TestToggleEffectAtCursor(t *testing.T) {
	m := NewModel()
	m.rightTab = tabEffects
	m.effects = &api.EffectsResponse{Effects: []effects.Effect{{Seq: 1}, {Seq: 2}}}
	m.effCursor = 1
	send(t, m, runes("x"))
	if _, ok := m.effSel[2]; !ok || len(m.effSel) != 1 {
		t.Fatalf("x 应勾上 #2: %v", m.effSel)
	}
	if !strings.Contains(m.actionMsg, "已勾选 #2") {
		t.Fatalf("勾选提示不符: %q", m.actionMsg)
	}
	send(t, m, runes("x"))
	if len(m.effSel) != 0 {
		t.Fatalf("再按 x 应取消勾选: %v", m.effSel)
	}
	// 没选行就勾 → 提示先选行
	m.effCursor = -1
	m.actionMsg = ""
	send(t, m, runes("x"))
	if !strings.Contains(m.actionMsg, "选中") {
		t.Fatalf("未选行勾选应提示先选行, got %q", m.actionMsg)
	}
}

// TestToggleSelectAll 全选后显示勾选标记，再按一次清空。
func TestToggleSelectAll(t *testing.T) {
	m := NewModel()
	m.rightTab = tabEffects
	m.client = &api.Client{}
	m.projMap = map[string]api.ProjectView{"p": {ID: "p"}}
	m.selID = "p"
	m.effects = &api.EffectsResponse{Effects: []effects.Effect{{Seq: 1}, {Seq: 2}, {Seq: 3}}}
	send(t, m, runes("X"))
	if len(m.effSel) != 3 {
		t.Fatalf("X 应全选 3 条: %v", m.effSel)
	}
	if got := m.effectsView(); !strings.Contains(got, "[x] #3") {
		t.Fatalf("全选后渲染应带 [x]:\n%s", got)
	}
	send(t, m, runes("X"))
	if len(m.effSel) != 0 {
		t.Fatalf("再按 X 应清空勾选: %v", m.effSel)
	}
}

// deadClient 给一个端口已关闭的 daemon：连接会立刻失败，用来验证"网关之后的
// 逻辑"而不真起 daemon。
func deadClient(t *testing.T) *api.Client {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return api.NewClient(&config.DaemonInfo{
		PID: os.Getpid(), Port: port, Token: "x",
		Exe: "dead", Started: time.Now().Format(time.RFC3339),
	})
}

// TestRevertEffectsDispatch enter 是"有勾选批量、无勾选撤选中行"的统一入口。
// 两条路径的失败文案不同（"批量撤回" vs "撤回失败"），用它来证明路由正确。
func TestRevertEffectsDispatch(t *testing.T) {
	newM := func() *Model {
		m := NewModel()
		m.client = deadClient(t)
		m.projMap = map[string]api.ProjectView{"p": {ID: "p"}}
		m.selID = "p"
		m.rightTab = tabEffects
		m.effects = &api.EffectsResponse{Effects: []effects.Effect{{Seq: 1}, {Seq: 2}}}
		return m
	}

	// 无勾选：走撤选中行
	m := newM()
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.actionMsg, "撤回失败") {
		t.Fatalf("无勾选应走撤选中行, got %q", m.actionMsg)
	}

	// 有勾选：走批量
	m = newM()
	m.effSel = map[int64]struct{}{1: {}, 2: {}}
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.actionMsg, "批量撤回") {
		t.Fatalf("有勾选应走批量撤回, got %q", m.actionMsg)
	}
}

// TestRevertSelectedGuards 批量撤回的闸：没连接、选中项不在列表。
func TestRevertSelectedGuards(t *testing.T) {
	m := NewModel()
	m.rightTab = tabEffects
	m.effSel = map[int64]struct{}{1: {}}
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.actionMsg, "尚未连接") {
		t.Fatalf("无 client 应提示未连接, got %q", m.actionMsg)
	}

	m = NewModel()
	m.client = deadClient(t)
	m.projMap = map[string]api.ProjectView{"x": {ID: "x"}}
	m.selID = "missing"
	m.rightTab = tabEffects
	m.effSel = map[int64]struct{}{1: {}}
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.actionMsg, "请先选择") {
		t.Fatalf("无效选中应提示先选择, got %q", m.actionMsg)
	}
}

// TestSelectedSeqsDesc 批量撤回要按 Seq 降序：先撤较新的，逆操作作用在更接近
// 该效果发生时的状态上。乱序集合的顺序不能交给 map 迭代。
func TestSelectedSeqsDesc(t *testing.T) {
	got := sortedSeqsDesc(map[int64]struct{}{1: {}, 9: {}, 5: {}})
	want := []int64{9, 5, 1}
	if len(got) != len(want) {
		t.Fatalf("len=%d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("降序不符: got %v, want %v", got, want)
		}
	}
	if got := sortedSeqsDesc(nil); len(got) != 0 {
		t.Fatalf("空集合应返回空切片, got %v", got)
	}
}

// TestSelectionConvergesOnFetch 栈刷新后勾选要收敛：勾了 #2 但 #2 被撤了，
// 再拉栈不能留着它，否则下次 enter 会对已不存在的编号发请求。
func TestSelectionConvergesOnFetch(t *testing.T) {
	m := NewModel()
	m.effects = &api.EffectsResponse{Effects: []effects.Effect{{Seq: 1}, {Seq: 2}, {Seq: 3}}}
	m.effSel = map[int64]struct{}{2: {}, 3: {}}
	send(t, m, Msg{eff: &api.EffectsResponse{Effects: []effects.Effect{{Seq: 1}, {Seq: 3}}}})
	if len(m.effSel) != 1 {
		t.Fatalf("#2 已不在栈里应被剔除, got %v", m.effSel)
	}
	if _, ok := m.effSel[3]; !ok {
		t.Fatalf("应保留仍在栈里的 #3: %v", m.effSel)
	}
}

// TestEffectsBatchKeysOnlyOnEffectsTab x/X 在别的标签页不能勾效果栈。
func TestEffectsBatchKeysOnlyOnEffectsTab(t *testing.T) {
	m := NewModel()
	m.effects = &api.EffectsResponse{Effects: []effects.Effect{{Seq: 1}, {Seq: 2}}}
	m.rightTab = 0 // 日志页
	send(t, m, runes("x"))
	if len(m.effSel) != 0 {
		t.Fatalf("日志页按 x 不应勾选效果栈: %v", m.effSel)
	}
	m.rightTab = tabEffects
	send(t, m, runes("x"))
	if len(m.effSel) != 1 {
		t.Fatalf("效果页按 x 应勾 1 条: %v", m.effSel)
	}
}

// TestEffectsConflictWarning 撤回前警告要可见：服务端给了冲突表时，有冲突的行带
// ⚠，选中行的具体后果（会顶掉谁）要写出来；无冲突时不出现 ⚠。
func TestEffectsConflictWarning(t *testing.T) {
	m := NewModel()
	m.rightTab = tabEffects // j 键只在效果页生效，没切页会被路由给列表
	m.client = &api.Client{}
	m.projMap = map[string]api.ProjectView{"p": {ID: "p"}}
	m.selID = "p"
	m.effects = &api.EffectsResponse{
		Effects: []effects.Effect{
			{Seq: 2, Kind: effects.KindWrite, Path: "a.txt"},
			{Seq: 1, Kind: effects.KindWrite, Path: "a.txt"},
		},
		Conflicts: map[int64][]effects.Conflict{
			1: {{Target: effects.SeqRef{Seq: 2, Kind: effects.KindWrite, Path: "a.txt"}, Reason: "后写的 #2 同路径"}},
		},
	}
	// 停在栈顶（#2）：#2 的行不带 ⚠（它没有冲突），#1 的行带（它有）。
	// 注意提示行里固定有"⚠ 表示"文案，所以只能逐行断言，不能全文搜索。
	got := m.effectsView()
	for _, line := range strings.Split(got, "\n") {
		if strings.Contains(line, "#2 写 a.txt") && strings.Contains(line, "⚠") {
			t.Fatalf("#2 无冲突，行不应带 ⚠:\n%s", got)
		}
	}
	// j 到 #1：#1 的行带 ⚠，且具体后果（会顶掉谁）可见
	send(t, m, runes("j"))
	got = m.effectsView()
	found := false
	for _, line := range strings.Split(got, "\n") {
		if strings.Contains(line, "#1 写 a.txt") && strings.Contains(line, "⚠") {
			found = true
		}
	}
	if !found {
		t.Fatalf("#1 有冲突应在栈行显示 ⚠:\n%s", got)
	}
	if !strings.Contains(got, "会覆盖 a.txt") {
		t.Fatalf("警告应写出会顶掉的路径:\n%s", got)
	}
}

// TestEffectsFilterMode 锁住 f 过滤模式的生命周期：f 进入、字符进输入框、
// enter 应用、esc 清除。每个状态转换都是用户可见行为，漏一条就是错的。
func TestEffectsFilterMode(t *testing.T) {
	m := NewModel()
	m.rightTab = tabEffects
	m.client = deadClient(t) // enter 会触发真实拉取，零值 client 会 panic
	m.projMap = map[string]api.ProjectView{"p": {ID: "p"}}
	m.selID = "p"

	// f 进入过滤态
	send(t, m, runes("f"))
	if !m.effFiltering {
		t.Fatal("按 f 应进入过滤态")
	}
	// 过滤态下 j 不移动光标——它被输入框吃掉了（这是过滤态该有的行为）
	send(t, m, runes("j"))
	if m.effCursor != 0 {
		t.Fatalf("过滤态下 j 不应移动光标, got %d", m.effCursor)
	}
	// 输入字符：进的是过滤输入框
	m.effFilterInput.SetValue("")
	send(t, m, runes("s"))
	send(t, m, runes("r"))
	if got := m.effFilterInput.Value(); got != "sr" {
		t.Fatalf("过滤态下字符应进输入框, got %q", got)
	}
	// esc 清除：清空输入框并退出
	send(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.effFiltering {
		t.Fatal("esc 应退出过滤态")
	}
	if m.effFilter != "" {
		t.Fatalf("esc 应清空过滤词, got %q", m.effFilter)
	}

	// enter 应用：过滤词进 m.effFilter，重新拉栈
	send(t, m, runes("f"))
	send(t, m, runes("src/"))
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.effFiltering {
		t.Fatal("enter 应退出过滤态")
	}
	if m.effFilter != "src/" {
		t.Fatalf("enter 应应用过滤词, got %q", m.effFilter)
	}
	// 应用后视图显示过滤状态
	got := m.effectsView()
	if !strings.Contains(got, "当前过滤: src/") {
		t.Fatalf("应用后应显示过滤状态:\n%s", got)
	}
}

// TestEffectsFilterOnlyOnEffectsTab f 在别的标签页不该进入过滤态（避免误吞列表键）。
func TestEffectsFilterOnlyOnEffectsTab(t *testing.T) {
	m := NewModel()
	m.rightTab = 0 // 日志页
	send(t, m, runes("f"))
	if m.effFiltering {
		t.Fatal("日志页按 f 不应进入过滤态")
	}
	m.rightTab = tabEffects
	send(t, m, runes("f"))
	if !m.effFiltering {
		t.Fatal("效果页按 f 应进入过滤态")
	}
}

// TestConflictMsgConversion 409 错误被转成"待确认强制撤回"消息，其它错误不匹配。
func TestConflictMsgConversion(t *testing.T) {
	msg, ok := conflictMsg(&api.HTTPError{StatusCode: 409, Message: "先撤 #2"}, "p", []int64{1})
	if !ok {
		t.Fatal("409 应匹配")
	}
	if msg.conflictKey != "p" || len(msg.conflictSeqs) != 1 || msg.conflictSeqs[0] != 1 {
		t.Fatalf("冲突消息内容不对: %+v", msg)
	}
	if !strings.Contains(msg.note, "先撤 #2") || !strings.Contains(msg.note, "再按一次 enter") {
		t.Fatalf("提示应带原因与操作引导: %q", msg.note)
	}
	// 非 409 不匹配
	if _, ok := conflictMsg(&api.HTTPError{StatusCode: 400, Message: "坏参数"}, "p", []int64{1}); ok {
		t.Fatal("400 不该被当成冲突")
	}
	if _, ok := conflictMsg(errors.New("连接失败"), "p", []int64{1}); ok {
		t.Fatal("普通错误不该被当成冲突")
	}
}

// TestPendingMatchesCurrent 待确认撤回只对"当前仍选着它"生效：
// pending 是"剩下没撤的"子集，所以只要它的每条还在勾选里就算对应；
// 把勾选改掉或移开光标就作废，避免确认半天前的一次撤回。
func TestPendingMatchesCurrent(t *testing.T) {
	m := NewModel()
	m.selID = "p"
	m.effects = &api.EffectsResponse{Effects: []effects.Effect{{Seq: 1}, {Seq: 2}, {Seq: 3}}}
	m.effPending = &pendingRevert{key: "p", seqs: []int64{2}}

	// 选中行正好是 #2
	m.effCursor = 1
	if !m.pendingMatchesCurrent() {
		t.Fatal("选中 #2 应与 pending 匹配")
	}
	// 移动光标到 #3 → 作废
	m.effCursor = 2
	if m.pendingMatchesCurrent() {
		t.Fatal("选中 #3 不该匹配 pending(#2)")
	}
	// 勾选 {#2,#1}：#2 还在勾选里 → 匹配（pending 是剩余子集）
	m.effSel = map[int64]struct{}{2: {}, 1: {}}
	if !m.pendingMatchesCurrent() {
		t.Fatal("pending(#2) 仍是勾选子集，应匹配")
	}
	// 勾选 {#1}：#2 被取消 → 作废
	m.effSel = map[int64]struct{}{1: {}}
	if m.pendingMatchesCurrent() {
		t.Fatal("取消勾选 #2 后不该匹配")
	}
	// 空勾选 + 光标在 #2 → 匹配
	m.effSel = nil
	m.effCursor = 1
	if !m.pendingMatchesCurrent() {
		t.Fatal("空勾选且选中 #2 应匹配")
	}
	// key 由 revertEffects 在调用前比对（pending.key == m.selID），不在这里重复检查
}

// TestRevertEffectsForceReuse pending 对应当前选择时带 force，否则清掉。
func TestRevertEffectsForceReuse(t *testing.T) {
	m := NewModel()
	m.rightTab = tabEffects
	m.client = deadClient(t)
	m.projMap = map[string]api.ProjectView{"p": {ID: "p"}}
	m.selID = "p"
	m.effects = &api.EffectsResponse{Effects: []effects.Effect{{Seq: 2}, {Seq: 1}}}

	// 无 pending：普通撤回（deadClient 会返回连接错误，不是 409）
	m.effPending = nil
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.effPending != nil {
		t.Fatal("普通撤回不该产生 pending")
	}

	// pending 对应当前选中行 → force 重试；deadClient 返回连接错误（非 409），pending 被清掉
	m.effCursor = 0
	m.effPending = &pendingRevert{key: "p", seqs: []int64{2}}
	send(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.effPending != nil {
		t.Fatal("重试后 pending 应清掉")
	}
}
