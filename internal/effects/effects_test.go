package effects

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPushPopAndPersistence(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)

	seq, err := l.NextSeq("p1")
	if err != nil || seq != 1 {
		t.Fatalf("NextSeq 空栈 = %d,%v，想要 1", seq, err)
	}
	now := time.Now()
	if err := l.Push(Effect{Seq: 1, ProjectID: "p1", Kind: KindWrite, Path: "a.yml", At: now}); err != nil {
		t.Fatalf("push: %v", err)
	}
	if err := l.Push(Effect{Seq: 2, ProjectID: "p1", Kind: KindDelete, Path: "b.yml", Backup: "b.yml", HadTarget: true, At: now}); err != nil {
		t.Fatalf("push: %v", err)
	}
	// 新实例重新读盘：效果栈必须还在（daemon 重启后撤回能力不能丢）。
	l2 := New(dir)
	es, err := l2.Load("p1")
	if err != nil || len(es) != 2 {
		t.Fatalf("load = %d 条, %v；想要 2", len(es), err)
	}
	if es[1].Kind != KindDelete || es[1].Path != "b.yml" {
		t.Fatalf("栈顶不对: %+v", es[1])
	}
	last, ok, err := l2.Last("p1")
	if err != nil || !ok || last.Seq != 2 {
		t.Fatalf("Last = %+v,%v,%v；想要 seq 2", last, ok, err)
	}
	e, ok, err := l2.Pop("p1")
	if err != nil || !ok || e.Seq != 2 {
		t.Fatalf("Pop = %+v,%v,%v；想要 seq 2", e, ok, err)
	}
	es, _ = l2.Load("p1")
	if len(es) != 1 {
		t.Fatalf("Pop 后应剩 1 条，实得 %d", len(es))
	}
	if e2, ok, err := l2.Pop("p1"); err != nil || !ok || e2.Seq != 1 {
		t.Fatalf("第二次 Pop = %+v,%v,%v", e2, ok, err)
	}
	if _, ok, err := l2.Pop("p1"); err != nil || ok {
		t.Fatalf("空栈 Pop 应返回 ok=false，实得 ok=%v err=%v", ok, err)
	}
}

// 栈深封顶：超过 MaxPerProject 丢最老的，并把它们的备份目录一起删掉。
func TestCapPrunesOldestAndBackups(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)
	oldBackup := l.BackupRoot("p1", 1)
	if err := os.MkdirAll(oldBackup, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	for i := 1; i <= MaxPerProject+2; i++ {
		if err := l.Push(Effect{Seq: int64(i), ProjectID: "p1", Kind: KindWrite, Path: "f", At: time.Now()}); err != nil {
			t.Fatalf("push %d: %v", i, err)
		}
	}
	es, err := l.Load("p1")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(es) != MaxPerProject {
		t.Fatalf("栈深 = %d，想要 %d", len(es), MaxPerProject)
	}
	if es[0].Seq != 3 {
		t.Fatalf("最老的应是 seq 3，实得 %d", es[0].Seq)
	}
	if _, err := os.Stat(oldBackup); !os.IsNotExist(err) {
		t.Fatalf("被淘汰的备份目录没删: %v", err)
	}
}

func TestRecentNewestFirst(t *testing.T) {
	l := New(t.TempDir())
	for i := 1; i <= 3; i++ {
		if err := l.Push(Effect{Seq: int64(i), ProjectID: "p", Kind: KindWrite, Path: filepath.Join("d", "f"), At: time.Now()}); err != nil {
			t.Fatalf("push: %v", err)
		}
	}
	es, err := l.Recent("p", 2)
	if err != nil || len(es) != 2 {
		t.Fatalf("recent = %d,%v", len(es), err)
	}
	if es[0].Seq != 3 || es[1].Seq != 2 {
		t.Fatalf("Recent 应新的在前: %+v", es)
	}
}

// 乱序撤回用 RemoveAt：只把效果从活动栈拿掉，**备份目录必须保留**，
// 因为这条效果还要进重做栈，撤回与重做都还要它的载荷。
func TestRemoveAtKeepsBackupForRedo(t *testing.T) {
	l := New(t.TempDir())
	backup := l.BackupPath("p", 2, "a.yml")
	if err := os.MkdirAll(filepath.Dir(backup), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(backup, []byte("v1\n"), 0o600); err != nil {
		t.Fatalf("seed backup: %v", err)
	}
	now := time.Now()
	for i := 1; i <= 3; i++ {
		if err := l.Push(Effect{Seq: int64(i), ProjectID: "p", Kind: KindWrite, Path: "a.yml", Backup: "a.yml", HadTarget: true, Forward: "a.yml", At: now}); err != nil {
			t.Fatalf("push: %v", err)
		}
	}
	e, ok, err := l.RemoveAt("p", 2)
	if err != nil || !ok || e.Seq != 2 {
		t.Fatalf("RemoveAt = %+v,%v,%v", e, ok, err)
	}
	es, _ := l.Load("p")
	if len(es) != 2 || es[0].Seq != 1 || es[1].Seq != 3 {
		t.Fatalf("移除后栈应保持顺序: %+v", es)
	}
	if _, err := os.Stat(backup); err != nil {
		t.Fatalf("RemoveAt 不该删备份: %v", err)
	}
	// 再插回：按 Seq 排序，原顺序复原。
	if err := l.Insert("p", e); err != nil {
		t.Fatalf("insert: %v", err)
	}
	es, _ = l.Load("p")
	if len(es) != 3 {
		t.Fatalf("插回后应有 3 条: %d", len(es))
	}
	for i := range es {
		if es[i].Seq != int64(i+1) {
			t.Fatalf("插回后应按 Seq 有序: %+v", es)
		}
	}
	if _, err := os.Stat(backup); err != nil {
		t.Fatalf("插回后备份应仍在: %v", err)
	}
}

// 撤回 -> 重做：PushRedo/PopRedo/Insert 三个原语的组合要能还原活动栈。
func TestRedoRoundTrip(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)
	now := time.Now()
	es := []Effect{
		{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "a", At: now},
		{Seq: 2, ProjectID: "p", Kind: KindWrite, Path: "a", At: now},
		{Seq: 3, ProjectID: "p", Kind: KindWrite, Path: "a", At: now},
	}
	for _, e := range es {
		if err := l.Push(e); err != nil {
			t.Fatalf("push: %v", err)
		}
	}
	if err := l.PushRedo(es[1]); err != nil {
		t.Fatalf("pushredo: %v", err)
	}
	redo, err := l.RedoList("p", 0)
	if err != nil || len(redo) != 1 || redo[0].Seq != 2 {
		t.Fatalf("redo list = %+v,%v", redo, err)
	}
	got, ok, err := l.PopRedo("p")
	if err != nil || !ok || got.Seq != 2 {
		t.Fatalf("popredo = %+v,%v,%v", got, ok, err)
	}
	if err := l.Insert("p", got); err != nil {
		t.Fatalf("insert: %v", err)
	}
	act, _ := l.Load("p")
	if len(act) != 3 || act[0].Seq != 1 || act[1].Seq != 2 || act[2].Seq != 3 {
		t.Fatalf("重做后活动栈不对: %+v", act)
	}
	// 新实例读盘：重做栈也要持久化。
	l2 := New(dir)
	redo, _ = l2.RedoList("p", 0)
	if len(redo) != 0 {
		t.Fatalf("重做后重做栈应为空: %+v", redo)
	}
}

// 新效果落地会让旧的重做项失去意义（状态已经分叉），必须清空重做栈；
// 清空时要把已经没人能重做的备份删掉，不留孤儿。
func TestPushClearsRedoAndOrphanBackups(t *testing.T) {
	l := New(t.TempDir())
	now := time.Now()
	if err := l.Push(Effect{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "a", At: now}); err != nil {
		t.Fatalf("push: %v", err)
	}
	if _, ok, err := l.RemoveAt("p", 1); err != nil || !ok {
		t.Fatalf("removeat: %v ok=%v", err, ok)
	}
	if err := l.PushRedo(Effect{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "a", At: now}); err != nil {
		t.Fatalf("pushredo: %v", err)
	}
	backup := l.BackupRoot("p", 1)
	if err := os.MkdirAll(backup, 0o700); err != nil {
		t.Fatalf("mkdir backup: %v", err)
	}
	if err := l.Push(Effect{Seq: 2, ProjectID: "p", Kind: KindWrite, Path: "b", At: now}); err != nil {
		t.Fatalf("push 2: %v", err)
	}
	redo, _ := l.RedoList("p", 0)
	if len(redo) != 0 {
		t.Fatalf("Push 后重做栈应清空: %+v", redo)
	}
	if _, err := os.Stat(backup); !os.IsNotExist(err) {
		t.Fatalf("重做栈清空后孤儿备份应被删掉: %v", err)
	}
}

// 重做栈也有深度上限：超过 MaxPerProject 时丢**最老的撤回**（栈头），
// 留下的是最常被撤回、也最可能再被重做的那几条。
func TestRedoStackCappedAtMaxPerProject(t *testing.T) {
	l := New(t.TempDir())
	for i := int64(1); i <= MaxPerProject+2; i++ {
		if err := l.PushRedo(Effect{Seq: i, ProjectID: "p", Kind: KindWrite, Path: "f", At: time.Now()}); err != nil {
			t.Fatalf("pushredo %d: %v", i, err)
		}
	}
	rs, err := l.loadRedoLocked("p")
	if err != nil {
		t.Fatalf("loadredo: %v", err)
	}
	if len(rs) != MaxPerProject {
		t.Fatalf("重做栈深 = %d，想要 %d", len(rs), MaxPerProject)
	}
	// 留下的应是最新的 MaxPerProject 条，1 和 2 被淘汰。
	if rs[0].Seq != 3 {
		t.Fatalf("最老的残留应是 seq 3，实得 %d", rs[0].Seq)
	}
	// 淘汰的项不该留下没人能重做的备份。
	if _, err := os.Stat(l.BackupRoot("p", 1)); !os.IsNotExist(err) {
		t.Fatalf("被淘汰的重做项备份没删: %v", err)
	}
}

// 重做栈按**撤回次序**存，弹出时从最近撤回的那条开始；
// RedoList 必须按弹出次序返回，而不是按 Seq 排。
// 乱序撤回下两者会不一致：先撤 #2 再撤 #1，重做应先 #1 后 #2。
func TestRedoListOrderMatchesPopOrder(t *testing.T) {
	l := New(t.TempDir())
	now := time.Now()
	for i := int64(1); i <= 3; i++ {
		if err := l.Push(Effect{Seq: i, ProjectID: "p", Kind: KindWrite, Path: "a", At: now}); err != nil {
			t.Fatalf("push: %v", err)
		}
	}
	// 先撤 #2，再撤 #1（乱序）。
	if _, ok, err := l.RemoveAt("p", 2); err != nil || !ok {
		t.Fatalf("removeat 2: %v ok=%v", err, ok)
	}
	if err := l.PushRedo(Effect{Seq: 2, ProjectID: "p", Kind: KindWrite, Path: "a", At: now}); err != nil {
		t.Fatalf("pushredo 2: %v", err)
	}
	if _, ok, err := l.RemoveAt("p", 1); err != nil || !ok {
		t.Fatalf("removeat 1: %v ok=%v", err, ok)
	}
	if err := l.PushRedo(Effect{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "a", At: now}); err != nil {
		t.Fatalf("pushredo 1: %v", err)
	}
	got, err := l.RedoList("p", 0)
	if err != nil {
		t.Fatalf("redolist: %v", err)
	}
	if len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 {
		t.Fatalf("RedoList 应按弹出次序（最近撤回在前）: %+v", got)
	}
	// PopRedo 必须返回同一条：最近撤回的 #1。
	e, ok, err := l.PopRedo("p")
	if err != nil || !ok || e.Seq != 1 {
		t.Fatalf("PopRedo = %+v,%v,%v；想要 #1", e, ok, err)
	}
	got, _ = l.RedoList("p", 0)
	if len(got) != 1 || got[0].Seq != 2 {
		t.Fatalf("弹出 #1 后应只剩 #2: %+v", got)
	}
}

// RedoList 的 limit 是"最近撤回的前 N 条"，不改变顺序。
func TestRedoListLimitKeepsPopOrder(t *testing.T) {
	l := New(t.TempDir())
	now := time.Now()
	for i := int64(1); i <= 3; i++ {
		if err := l.PushRedo(Effect{Seq: i, ProjectID: "p", Kind: KindWrite, Path: "a", At: now}); err != nil {
			t.Fatalf("pushredo: %v", err)
		}
	}
	got, err := l.RedoList("p", 2)
	if err != nil {
		t.Fatalf("redolist: %v", err)
	}
	if len(got) != 2 || got[0].Seq != 3 || got[1].Seq != 2 {
		t.Fatalf("limit=2 应保留最近两条: %+v", got)
	}
}

// 重做栈也要持久化：daemon 重启后，已撤回未重做的效果不能丢。
func TestRedoStackPersistedAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)
	e := Effect{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "a", Backup: "a", HadTarget: true, Forward: "a", At: time.Now()}
	if err := l.Push(e); err != nil {
		t.Fatalf("push: %v", err)
	}
	if _, ok, err := l.RemoveAt("p", 1); err != nil || !ok {
		t.Fatalf("removeat: %v ok=%v", err, ok)
	}
	if err := l.PushRedo(e); err != nil {
		t.Fatalf("pushredo: %v", err)
	}
	// 新实例：重做栈要还在，且能弹出同一条。
	l2 := New(dir)
	got, err := l2.RedoList("p", 0)
	if err != nil || len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("重启后重做栈 = %+v,%v", got, err)
	}
	e2, ok, err := l2.PopRedo("p")
	if err != nil || !ok || e2.Seq != 1 {
		t.Fatalf("重启后 PopRedo = %+v,%v,%v", e2, ok, err)
	}
}

// 重做栈淘汰重做项时，不能删掉仍在活动栈里的效果的备份——
// 那条效果还可能被 LIFO 撤回，删了就没载荷了。
func TestRedoCapKeepsActiveBackups(t *testing.T) {
	l := New(t.TempDir())
	now := time.Now()
	// 活动栈里留一条 #1，它的备份不能被重做栈淘汰误删。
	act := Effect{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "a", Backup: "a", HadTarget: true, Forward: "a", At: now}
	if err := l.Push(act); err != nil {
		t.Fatalf("push act: %v", err)
	}
	if err := os.MkdirAll(l.BackupRoot("p", 1), 0o700); err != nil {
		t.Fatalf("mkdir backup: %v", err)
	}
	for i := int64(2); i <= MaxPerProject+1; i++ {
		if err := l.PushRedo(Effect{Seq: i, ProjectID: "p", Kind: KindWrite, Path: "f", At: now}); err != nil {
			t.Fatalf("pushredo %d: %v", i, err)
		}
	}
	if _, err := os.Stat(l.BackupRoot("p", 1)); err != nil {
		t.Fatalf("活动栈里的效果备份被误删: %v", err)
	}
	// 活动栈里的那条仍然可撤回（At 能找到它）。
	if _, _, ok, err := l.At("p", 1); err != nil || !ok {
		t.Fatalf("活动栈 #1 应仍在: ok=%v err=%v", ok, err)
	}
}

// Insert 幂等：同一个编号插两次不该产生重复条目。
func TestInsertIdempotent(t *testing.T) {
	l := New(t.TempDir())
	now := time.Now()
	if err := l.Push(Effect{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "a", At: now}); err != nil {
		t.Fatalf("push: %v", err)
	}
	if err := l.Insert("p", Effect{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "a", At: now}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	es, _ := l.Load("p")
	if len(es) != 1 {
		t.Fatalf("同编号插两次应仍只有 1 条，实得 %d: %+v", len(es), es)
	}
}

// 效果栈与重做栈按项目隔离：一个项目的重做项不能污染另一个项目。
func TestStacksIsolatedByProject(t *testing.T) {
	l := New(t.TempDir())
	now := time.Now()
	if err := l.Push(Effect{Seq: 1, ProjectID: "a", Kind: KindWrite, Path: "x", At: now}); err != nil {
		t.Fatalf("push a: %v", err)
	}
	if err := l.Push(Effect{Seq: 1, ProjectID: "b", Kind: KindWrite, Path: "y", At: now}); err != nil {
		t.Fatalf("push b: %v", err)
	}
	if err := l.PushRedo(Effect{Seq: 1, ProjectID: "a", Kind: KindWrite, Path: "x", At: now}); err != nil {
		t.Fatalf("pushredo a: %v", err)
	}
	if got, _ := l.RedoList("b", 0); len(got) != 0 {
		t.Fatalf("项目 b 不该看到 a 的重做项: %+v", got)
	}
	if _, _, ok, err := l.At("b", 1); err != nil || !ok {
		t.Fatalf("项目 b 的效果栈不对: ok=%v err=%v", ok, err)
	}
	if got, _ := l.RedoList("a", 0); len(got) != 1 || got[0].ProjectID != "a" {
		t.Fatalf("项目 a 的重做栈不对: %+v", got)
	}
}
