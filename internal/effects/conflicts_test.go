package effects

import "testing"

// TestConflicts 钉住乱序撤回冲突表的规则：同路径、更大的 Seq 才算冲突；路径不同
// 不算；栈顶（没有更大 Seq）天然无冲突。这是四个客户端共用的"撤回前警告"，
// 规则错了要么漏报（用户丢了内容没被提醒），要么误报（用户被吓住不敢撤）。
func TestConflicts(t *testing.T) {
	es := []Effect{
		{Seq: 4, Kind: KindWrite, Path: "src/D.java"},
		{Seq: 3, Kind: KindWrite, Path: "src/A.java"},
		{Seq: 2, Kind: KindWrite, Path: "src/A.java"}, // #1、#2 同路径
		{Seq: 1, Kind: KindDelete, Path: "old/B.txt"},
	}
	got := Conflicts(es)

	// #1 (old/B.txt)：无冲突
	if c := got[1]; len(c) != 0 {
		t.Fatalf("#1 不该有冲突: %+v", c)
	}
	// #2 (A.java)：#3 是同路径更大 Seq，冲突
	if c := got[2]; len(c) != 1 || c[0].Target.Seq != 3 {
		t.Fatalf("#2 应与 #3 冲突: %+v", got[2])
	}
	// #3 (A.java)：#4 路径不同，无冲突
	if c := got[3]; len(c) != 0 {
		t.Fatalf("#3 路径与 #4 不同，不该有冲突: %+v", c)
	}
	// #4 是栈顶：天然无冲突
	if c := got[4]; len(c) != 0 {
		t.Fatalf("#4 是栈顶，不该有冲突: %+v", c)
	}
}

// TestConflictsDeleteRevertedSamePath 撤掉一条**删除**效果同样会顶掉后写：
// 删除的逆是"把备份放回去"，后来写的文件会被旧备份覆盖。
func TestConflictsDeleteRevertedSamePath(t *testing.T) {
	es := []Effect{
		{Seq: 3, Kind: KindWrite, Path: "config.txt"}, // 后来重新写了
		{Seq: 2, Kind: KindWrite, Path: "config.txt"},
		{Seq: 1, Kind: KindDelete, Path: "config.txt"}, // 最早删过它
	}
	got := Conflicts(es)
	if c := got[1]; len(c) != 2 {
		t.Fatalf("撤 #1（删）应与 #2、#3 都冲突: %+v", got[1])
	}
	if len(got[2]) != 1 || got[2][0].Target.Seq != 3 {
		t.Fatalf("撤 #2 应只与 #3 冲突: %+v", got[2])
	}
}

// TestConflictsEmptyAndSingle 空栈返回 nil（序列化层负责转成空对象），单条无条目。
func TestConflictsEmptyAndSingle(t *testing.T) {
	if got := Conflicts(nil); got != nil {
		t.Fatalf("空栈应返回 nil, got %v", got)
	}
	got := Conflicts([]Effect{{Seq: 1, Kind: KindWrite, Path: "a.txt"}})
	if len(got) != 0 {
		t.Fatalf("单条不该有冲突条目, got %v", got)
	}
}
