package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"runlite/internal/config"
	"runlite/internal/effects"
)

func newExecProject(t *testing.T) (*Service, string) {
	t.Helper()
	home := t.TempDir()
	svc, err := New(config.For(home))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	dir := t.TempDir()
	p, err := svc.Add(AddRequest{Dir: dir, Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	return svc, p.ID
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

// 写入是"效果"：覆盖已有文件时逆操作是恢复旧内容；新建文件时逆操作是删除。
// 连续两次保存要能逐层退回（LIFO），退到底之后再撤回要明确说没有可撤回的。
func TestWriteRevertWalksBackSaves(t *testing.T) {
	svc, id := newExecProject(t)
	dir := t.TempDir() // 只是给下面的断言一个可读路径；实际路径从 svc 解析
	p, err := svc.Resolve(id)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	dir = filepath.FromSlash(p.Dir)
	path := filepath.Join(dir, "application.yml")
	if err := os.WriteFile(path, []byte("original\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := svc.WriteFile(id, "application.yml", "v1\n"); err != nil {
		t.Fatalf("write1: %v", err)
	}
	if err := svc.WriteFile(id, "application.yml", "v2\n"); err != nil {
		t.Fatalf("write2: %v", err)
	}
	e, remained, err := svc.RevertLast(id)
	if err != nil {
		t.Fatalf("revert1: %v", err)
	}
	if e.Kind != effects.KindWrite || e.Path != "application.yml" || e.Seq != 2 {
		t.Fatalf("撤回的效果不对: %+v", e)
	}
	if remained != 1 {
		t.Fatalf("撤销一层后剩余 %d，想要 1", remained)
	}
	if got := mustRead(t, path); got != "v1\n" {
		t.Fatalf("第一次撤回后 = %q，想要 v1", got)
	}
	if _, remained, err = svc.RevertLast(id); err != nil || remained != 0 {
		t.Fatalf("revert2 = %d,%v", remained, err)
	}
	if got := mustRead(t, path); got != "original\n" {
		t.Fatalf("第二次撤回后 = %q，想要原文", got)
	}
	if _, _, err := svc.RevertLast(id); !errors.Is(err, effects.ErrEmpty) {
		t.Fatalf("空栈撤回应返回 ErrEmpty，实得 %v", err)
	}

	// 新建文件：撤回 = 把这次新建删掉。
	if err := svc.WriteFile(id, "new.txt", "hi\n"); err != nil {
		t.Fatalf("write new: %v", err)
	}
	e, _, err = svc.RevertLast(id)
	if err != nil {
		t.Fatalf("revert new: %v", err)
	}
	if e.HadTarget {
		t.Fatalf("新建文件的 HadTarget 应为 false: %+v", e)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("撤回新建后文件还在: %v", err)
	}
}

func TestDeleteRevertRestoresContent(t *testing.T) {
	svc, id := newExecProject(t)
	p, _ := svc.Resolve(id)
	path := filepath.Join(filepath.FromSlash(p.Dir), "conf", "app.properties")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte("k=v\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := svc.DeleteFile(id, "conf/app.properties"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("删除后文件仍在: %v", err)
	}
	e, remained, err := svc.RevertLast(id)
	if err != nil {
		t.Fatalf("revert delete: %v", err)
	}
	if e.Kind != effects.KindDelete || remained != 0 {
		t.Fatalf("效果 = %+v, 剩余 %d", e, remained)
	}
	if got := mustRead(t, path); got != "k=v\n" {
		t.Fatalf("恢复后 = %q", got)
	}
	// 不存在的路径按幂等处理，不产生效果。
	if err := svc.DeleteFile(id, "conf/app.properties"); err != nil {
		t.Fatalf("delete again: %v", err)
	}
	if err := svc.DeleteFile(id, "conf/app.properties"); err != nil {
		t.Fatalf("delete missing: %v", err)
	}
}

// 效果栈要落在 ~/.runlite/effects 下，备份跟着效果编号走；列出时新的在前。
func TestEffectsArePersistedUnderHome(t *testing.T) {
	home := t.TempDir()
	svc, err := New(config.For(home))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := svc.WriteFile(p.ID, "a.txt", "1"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := svc.WriteFile(p.ID, "a.txt", "2"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "effects", p.ID+".json")); err != nil {
		t.Fatalf("效果日志不在 home 下: %v", err)
	}
	es, err := svc.Effects(p.ID, 5)
	if err != nil || len(es) != 2 {
		t.Fatalf("effects = %d,%v", len(es), err)
	}
	if es[0].Seq != 2 || es[1].Seq != 1 {
		t.Fatalf("列出顺序应新的在前: %+v", es)
	}
	if _, err := os.Stat(svc.paths.Effects); err != nil {
		t.Fatalf("effects 目录不存在: %v", err)
	}
}

// 注销项目要把它的效果栈与备份一起收走：否则留下没人能撤回的孤儿文件。
func TestRemoveProjectDropsEffects(t *testing.T) {
	home := t.TempDir()
	svc, err := New(config.For(home))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := svc.WriteFile(p.ID, "a.txt", "1"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := svc.Remove(p.ID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "effects", p.ID+".json")); !os.IsNotExist(err) {
		t.Fatalf("效果日志没被清掉: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "effects", p.ID)); !os.IsNotExist(err) {
		t.Fatalf("备份目录没被清掉: %v", err)
	}
}

// 乱序撤回 + 重做：不只能撤栈顶。撤回 #2 会把文件恢复成 #2 之前的旧内容，
// 重做 #2 再用当时写下的正向载荷把内容写回去。
//
// 注意：乱序撤回不保证"回到该效果发生前的状态"——#3 还留在栈里，磁盘上此时
// 是 #2 前的内容，而不是 #3 的内容。这是扩展能力，不是 Theorem 16 的精确性。
func TestRevertOutOfOrderAndRedo(t *testing.T) {
	svc, id := newExecProject(t)
	p, _ := svc.Resolve(id)
	path := filepath.Join(filepath.FromSlash(p.Dir), "application.yml")
	if err := os.WriteFile(path, []byte("original\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, v := range []string{"v1\n", "v2\n", "v3\n"} {
		if err := svc.WriteFile(id, "application.yml", v); err != nil {
			t.Fatalf("write %q: %v", v, err)
		}
	}

	e, remained, err := svc.RevertAt(id, 2, true) // force：本测试验的是撤回机制，冲突守卫另有测试
	if err != nil {
		t.Fatalf("revert #2: %v", err)
	}
	if e.Seq != 2 || remained != 2 {
		t.Fatalf("乱序撤回 #2 = %+v，剩余 %d；想要 seq 2 剩 2", e, remained)
	}
	if got := mustRead(t, path); got != "v1\n" {
		t.Fatalf("撤回 #2 后 = %q，想要 v1", got)
	}

	re, remained, err := svc.Redo(id)
	if err != nil {
		t.Fatalf("redo: %v", err)
	}
	if re.Seq != 2 || remained != 3 {
		t.Fatalf("重做 #2 = %+v，剩余 %d", re, remained)
	}
	if got := mustRead(t, path); got != "v2\n" {
		t.Fatalf("重做 #2 后 = %q，想要 v2", got)
	}
	// 重做后效果按编号回到原顺序。
	es, _ := svc.Effects(id, 10)
	if len(es) != 3 || es[0].Seq != 3 || es[2].Seq != 1 {
		t.Fatalf("重做后效果栈顺序不对: %+v", es)
	}
	// 重做栈空了，不能再重做。必须用重做专用错误——复用 ErrEmpty 会让用户
	// 点「重做」时看到"没有可撤回的文件操作"，语义完全错位。
	if _, _, err := svc.Redo(id); !errors.Is(err, effects.ErrEmptyRedo) {
		t.Fatalf("重做栈空时应 ErrEmptyRedo，实得 %v", err)
	}
}

// LIFO 撤回之后也能重做：撤回 #2 恢复 v1，重做 #2 恢复 v2。
func TestRedoLastRevert(t *testing.T) {
	svc, id := newExecProject(t)
	p, _ := svc.Resolve(id)
	path := filepath.Join(filepath.FromSlash(p.Dir), "a.txt")
	if err := os.WriteFile(path, []byte("orig\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := svc.WriteFile(id, "a.txt", "v1\n"); err != nil {
		t.Fatalf("write1: %v", err)
	}
	if err := svc.WriteFile(id, "a.txt", "v2\n"); err != nil {
		t.Fatalf("write2: %v", err)
	}
	e, _, err := svc.RevertLast(id)
	if err != nil || e.Seq != 2 {
		t.Fatalf("revert = %+v,%v", e, err)
	}
	if got := mustRead(t, path); got != "v1\n" {
		t.Fatalf("撤回后 = %q", got)
	}
	re, _, err := svc.Redo(id)
	if err != nil || re.Seq != 2 {
		t.Fatalf("redo = %+v,%v", re, err)
	}
	if got := mustRead(t, path); got != "v2\n" {
		t.Fatalf("重做后 = %q", got)
	}
	if _, _, err := svc.Redo(id); !errors.Is(err, effects.ErrEmptyRedo) {
		t.Fatalf("再次重做应 ErrEmptyRedo，实得 %v", err)
	}
}

// 删除效果的乱序撤回/重做：撤回 = 放回被删内容，重做 = 再删一次。
func TestOutOfOrderDeleteRevertAndRedo(t *testing.T) {
	svc, id := newExecProject(t)
	p, _ := svc.Resolve(id)
	del := filepath.Join(filepath.FromSlash(p.Dir), "conf", "app.properties")
	if err := os.MkdirAll(filepath.Dir(del), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(del, []byte("k=v\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := svc.DeleteFile(id, "conf/app.properties"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := svc.WriteFile(id, "other.txt", "x"); err != nil {
		t.Fatalf("write: %v", err)
	}
	// 乱序撤 #1（那条删除）。
	e, remained, err := svc.RevertAt(id, 1, true)
	if err != nil || e.Seq != 1 {
		t.Fatalf("revert #1 = %+v,%v", e, err)
	}
	if remained != 1 {
		t.Fatalf("剩余 %d，想要 1（只有 #2）", remained)
	}
	if got := mustRead(t, del); got != "k=v\n" {
		t.Fatalf("撤回删除后 = %q", got)
	}
	// 重做 #1：再删一次。
	re, remained, err := svc.Redo(id)
	if err != nil || re.Seq != 1 {
		t.Fatalf("redo = %+v,%v", re, err)
	}
	if remained != 2 {
		t.Fatalf("重做后剩余 %d，想要 2", remained)
	}
	if _, err := os.Stat(del); !os.IsNotExist(err) {
		t.Fatalf("重做删除后文件仍在: %v", err)
	}
}

// 乱序撤回不存在的编号必须报错，且不动磁盘、不清栈。
func TestRevertUnknownSeq(t *testing.T) {
	svc, id := newExecProject(t)
	if err := svc.WriteFile(id, "a.txt", "1"); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, _, err := svc.RevertAt(id, 99, true)
	if err == nil {
		t.Fatalf("撤回不存在的编号应报错")
	}
	if es, _ := svc.Effects(id, 10); len(es) != 1 {
		t.Fatalf("报错后效果栈不该变: %+v", es)
	}
}

// 升级前记录没有正向载荷：重做必须明确报错，并把效果留在重做栈里，
// 而不是静默写坏文件。
func TestRedoWithoutForwardPayloadFails(t *testing.T) {
	svc, id := newExecProject(t)
	old := effects.Effect{Seq: 1, ProjectID: id, Kind: effects.KindWrite, Path: "old.txt",
		Backup: "old.txt", HadTarget: true, At: time.Now()}
	if err := svc.effects.Push(old); err != nil {
		t.Fatalf("push: %v", err)
	}
	if err := svc.effects.PushRedo(old); err != nil {
		t.Fatalf("pushredo: %v", err)
	}
	if _, _, err := svc.Redo(id); err == nil {
		t.Fatalf("没有正向载荷的重做应报错")
	}
	redo, _ := svc.effects.RedoList(id, 0)
	if len(redo) != 1 || redo[0].Seq != 1 {
		t.Fatalf("重做失败后效果应留在重做栈: %+v", redo)
	}
}

// 新写入会让已有的重做项失效（状态已经分叉），重做栈要被清掉。
func TestNewWriteClearsRedo(t *testing.T) {
	svc, id := newExecProject(t)
	p, _ := svc.Resolve(id)
	path := filepath.Join(filepath.FromSlash(p.Dir), "a.txt")
	if err := os.WriteFile(path, []byte("orig\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := svc.WriteFile(id, "a.txt", "v1\n"); err != nil {
		t.Fatalf("write1: %v", err)
	}
	if _, _, err := svc.RevertLast(id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	redo, _ := svc.RedoList(id, 0)
	if len(redo) != 1 {
		t.Fatalf("撤回后应有 1 条重做: %+v", redo)
	}
	if err := svc.WriteFile(id, "a.txt", "v2\n"); err != nil {
		t.Fatalf("write2: %v", err)
	}
	redo, _ = svc.RedoList(id, 0)
	if len(redo) != 0 {
		t.Fatalf("新写入后重做栈应清空: %+v", redo)
	}
}

// 连续两次乱序撤回：重做栈按**撤回次序**存，重做要按逆序一条条弹回来。
// 先撤 #2 再撤 #1，重做必须先 #1（最近撤回）后 #2。
func TestMultipleOutOfOrderRevertsRedoInReverseOrder(t *testing.T) {
	svc, id := newExecProject(t)
	p, _ := svc.Resolve(id)
	path := filepath.Join(filepath.FromSlash(p.Dir), "a.txt")
	if err := os.WriteFile(path, []byte("orig\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, v := range []string{"v1\n", "v2\n", "v3\n"} {
		if err := svc.WriteFile(id, "a.txt", v); err != nil {
			t.Fatalf("write %q: %v", v, err)
		}
	}

	if _, _, err := svc.RevertAt(id, 2, true); err != nil {
		t.Fatalf("revert #2: %v", err)
	}
	if _, _, err := svc.RevertAt(id, 1, true); err != nil {
		t.Fatalf("revert #1: %v", err)
	}
	redo, _ := svc.RedoList(id, 0)
	if len(redo) != 2 || redo[0].Seq != 1 || redo[1].Seq != 2 {
		t.Fatalf("重做栈应按最近撤回在前: %+v", redo)
	}
	// 磁盘此时是 #1 前的原文。
	if got := mustRead(t, path); got != "orig\n" {
		t.Fatalf("两次乱序撤回后 = %q，想要原文", got)
	}

	// 重做 #1：把当时写下的 v1 写回去。
	re, remained, err := svc.Redo(id)
	if err != nil || re.Seq != 1 {
		t.Fatalf("第一次重做 = %+v,%v", re, err)
	}
	if remained != 2 {
		t.Fatalf("重做 #1 后剩余 %d，想要 2（#2 撤了 #3 在）", remained)
	}
	if got := mustRead(t, path); got != "v1\n" {
		t.Fatalf("重做 #1 后 = %q，想要 v1", got)
	}
	// 重做 #2：v2。
	re, remained, err = svc.Redo(id)
	if err != nil || re.Seq != 2 {
		t.Fatalf("第二次重做 = %+v,%v", re, err)
	}
	if remained != 3 {
		t.Fatalf("重做 #2 后剩余 %d，想要 3", remained)
	}
	if got := mustRead(t, path); got != "v2\n" {
		t.Fatalf("重做 #2 后 = %q，想要 v2", got)
	}
}

// 乱序撤回后栈顶变了：撤回 #2 之后 #3 还在栈顶，LIFO 撤回要撤的是 #3。
func TestLifoAfterOutOfOrderRevert(t *testing.T) {
	svc, id := newExecProject(t)
	p, _ := svc.Resolve(id)
	path := filepath.Join(filepath.FromSlash(p.Dir), "a.txt")
	if err := os.WriteFile(path, []byte("orig\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, v := range []string{"v1\n", "v2\n", "v3\n"} {
		if err := svc.WriteFile(id, "a.txt", v); err != nil {
			t.Fatalf("write %q: %v", v, err)
		}
	}
	if _, _, err := svc.RevertAt(id, 2, true); err != nil {
		t.Fatalf("revert #2: %v", err)
	}
	// 栈里剩 #1、#3，栈顶是 #3。
	e, remained, err := svc.RevertLast(id)
	if err != nil || e.Seq != 3 {
		t.Fatalf("LIFO 应撤回 #3，实得 %+v,%v", e, err)
	}
	if remained != 1 {
		t.Fatalf("剩余 %d，想要 1", remained)
	}
	// 磁盘现在回到 #3 之前的备份（v2）。
	if got := mustRead(t, path); got != "v2\n" {
		t.Fatalf("LIFO 撤回 #3 后 = %q，想要 v2", got)
	}
}

// 已经撤回的效果不能再按编号撤回第二次：它不在活动栈里了。
func TestRevertAtAlreadyRevertedSeqFails(t *testing.T) {
	svc, id := newExecProject(t)
	p, _ := svc.Resolve(id)
	path := filepath.Join(filepath.FromSlash(p.Dir), "a.txt")
	if err := os.WriteFile(path, []byte("orig\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := svc.WriteFile(id, "a.txt", "v1\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, _, err := svc.RevertAt(id, 1, true); err != nil {
		t.Fatalf("第一次撤回: %v", err)
	}
	if _, _, err := svc.RevertAt(id, 1, true); err == nil {
		t.Fatalf("已撤回的效果再撤回应报错")
	}
	// 磁盘状态不该被第二次调用碰。
	if got := mustRead(t, path); got != "orig\n" {
		t.Fatalf("报错后磁盘被改动: %q", got)
	}
}

// 乱序撤回按编号定位：撤 #1（最老）也要能用，且撤完栈里只剩后面的。
func TestRevertAtFirstElement(t *testing.T) {
	svc, id := newExecProject(t)
	p, _ := svc.Resolve(id)
	path := filepath.Join(filepath.FromSlash(p.Dir), "a.txt")
	if err := os.WriteFile(path, []byte("orig\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, v := range []string{"v1\n", "v2\n"} {
		if err := svc.WriteFile(id, "a.txt", v); err != nil {
			t.Fatalf("write %q: %v", v, err)
		}
	}
	e, remained, err := svc.RevertAt(id, 1, true)
	if err != nil || e.Seq != 1 {
		t.Fatalf("撤 #1 = %+v,%v", e, err)
	}
	if remained != 1 {
		t.Fatalf("剩余 %d，想要 1", remained)
	}
	es, _ := svc.Effects(id, 10)
	if len(es) != 1 || es[0].Seq != 2 {
		t.Fatalf("撤 #1 后栈应只剩 #2: %+v", es)
	}
	// 磁盘：#1 的逆是恢复原文。
	if got := mustRead(t, path); got != "orig\n" {
		t.Fatalf("撤 #1 后 = %q，想要原文", got)
	}
}

// 重做写的是当时留下的正向载荷：即使文件后来被别的编辑器改过，
// 重做也会用 runlite 存档的内容覆盖，而不是猜当前内容。
func TestRedoUsesStoredForwardPayload(t *testing.T) {
	svc, id := newExecProject(t)
	p, _ := svc.Resolve(id)
	path := filepath.Join(filepath.FromSlash(p.Dir), "a.txt")
	if err := os.WriteFile(path, []byte("orig\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := svc.WriteFile(id, "a.txt", "runlite-content\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, _, err := svc.RevertLast(id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	// 外部编辑器改了文件：重做不该拿这个"新"内容，而要用存档的。
	if err := os.WriteFile(path, []byte("external-edit\n"), 0o644); err != nil {
		t.Fatalf("external edit: %v", err)
	}
	if _, _, err := svc.Redo(id); err != nil {
		t.Fatalf("redo: %v", err)
	}
	if got := mustRead(t, path); got != "runlite-content\n" {
		t.Fatalf("重做后 = %q，想要 runlite 存档内容", got)
	}
}

// 撤回一条旧删除会覆盖后来的写入：删除效果的逆是"把备份放回去"，
// 后来者写的内容会被旧内容顶掉。这是乱序撤回的已知代价，不是精确性。
func TestRevertOldDeleteClobbersLaterWrite(t *testing.T) {
	svc, id := newExecProject(t)
	p, _ := svc.Resolve(id)
	path := filepath.Join(filepath.FromSlash(p.Dir), "conf", "app.properties")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte("k=old\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// #1 删掉它。
	if err := svc.DeleteFile(id, "conf/app.properties"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// #2 又写了一个新内容。
	if err := svc.WriteFile(id, "conf/app.properties", "k=new\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	// 乱序撤 #1：把旧内容放回去，顶掉 #2 的新内容。
	if _, _, err := svc.RevertAt(id, 1, true); err != nil {
		t.Fatalf("revert #1: %v", err)
	}
	if got := mustRead(t, path); got != "k=old\n" {
		t.Fatalf("撤旧删除后 = %q，想要旧内容（会顶掉后续写入）", got)
	}
	// 重做 #1 再把文件删掉：#2 的新内容随之消失，这是乱序的代价。
	if _, _, err := svc.Redo(id); err != nil {
		t.Fatalf("redo: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("重做删除后文件应消失: %v", err)
	}
}

// 正向载荷文件被外部删掉时，重做要明确失败，并把效果留在重做栈里，
// 让用户能继续看到"还有一条可重做"，而不是静默写坏文件。
func TestRedoFailsWhenForwardPayloadMissing(t *testing.T) {
	svc, id := newExecProject(t)
	p, _ := svc.Resolve(id)
	path := filepath.Join(filepath.FromSlash(p.Dir), "a.txt")
	if err := os.WriteFile(path, []byte("orig\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := svc.WriteFile(id, "a.txt", "v1\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, _, err := svc.RevertLast(id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	// 外部把 .forward 存档弄丢。
	if err := os.RemoveAll(svc.effects.BackupRoot(id, 1)); err != nil {
		t.Fatalf("rm forward: %v", err)
	}
	if _, _, err := svc.Redo(id); err == nil {
		t.Fatalf("正向载荷缺失时重做应报错")
	}
	redo, _ := svc.RedoList(id, 0)
	if len(redo) != 1 || redo[0].Seq != 1 {
		t.Fatalf("重做失败后效果应留在重做栈: %+v", redo)
	}
}

// 效果栈有深度上限：超过 MaxPerProject 之后最老的那条被丢掉，
// 按它的编号乱序撤回要明确报错，而不是操作一条已经不存在的效果。
func TestRevertAtPrunedSeqFails(t *testing.T) {
	svc, id := newExecProject(t)
	for i := 0; i < effects.MaxPerProject+1; i++ {
		if err := svc.WriteFile(id, "a.txt", fmt.Sprintf("v%d\n", i)); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	// 最老的 #1 被淘汰，留下的是 #2..#(MaxPerProject+1)。
	if _, _, err := svc.RevertAt(id, 1, true); err == nil {
		t.Fatalf("已被淘汰的 #1 不应还能撤回")
	}
	// 栈顶仍是最后一条。
	e, _, err := svc.RevertLast(id)
	if err != nil || e.Seq != effects.MaxPerProject+1 {
		t.Fatalf("LIFO 应撤回 #%d，实得 %+v,%v", effects.MaxPerProject+1, e, err)
	}
}

// 负数编号不是合法编号：按编号撤回要报错，且不动任何状态。
func TestRevertAtNegativeSeqFails(t *testing.T) {
	svc, id := newExecProject(t)
	if err := svc.WriteFile(id, "a.txt", "1"); err != nil {
		t.Fatalf("write: %v", err)
	}
	before, _ := svc.Effects(id, 10)
	if _, _, err := svc.RevertAt(id, -5, true); err == nil {
		t.Fatalf("负数编号应报错")
	}
	after, _ := svc.Effects(id, 10)
	if len(after) != len(before) {
		t.Fatalf("报错后效果栈不该变: %d -> %d", len(before), len(after))
	}
}

// 效果栈与重做栈按项目隔离：撤一个项目不能影响另一个。
func TestOutOfOrderRevertIsolatedByProject(t *testing.T) {
	svc, err := New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	pa, err := svc.Add(AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add a: %v", err)
	}
	pb, err := svc.Add(AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add b: %v", err)
	}
	if err := svc.WriteFile(pa.ID, "a.txt", "1"); err != nil {
		t.Fatalf("write a: %v", err)
	}
	if err := svc.WriteFile(pb.ID, "b.txt", "2"); err != nil {
		t.Fatalf("write b: %v", err)
	}
	if _, _, err := svc.RevertAt(pa.ID, 1, true); err != nil {
		t.Fatalf("revert a #1: %v", err)
	}
	// 项目 b 的效果栈与重做栈都不该动。
	if es, _ := svc.Effects(pb.ID, 10); len(es) != 1 {
		t.Fatalf("项目 b 的效果栈被影响: %+v", es)
	}
	if redo, _ := svc.RedoList(pb.ID, 0); len(redo) != 0 {
		t.Fatalf("项目 b 的重做栈被污染: %+v", redo)
	}
	// 项目 a 的重做栈里应该有 #1，且重做回的是 a 的文件。
	redo, _ := svc.RedoList(pa.ID, 0)
	if len(redo) != 1 || redo[0].Seq != 1 {
		t.Fatalf("项目 a 的重做栈不对: %+v", redo)
	}
}

// TestRevertAtConflictGuard 是冲突拦截的核心契约：
//   - 同路径多次写入后，乱序撤旧的那条（force=false）→ *ConflictError，磁盘与栈都不动；
//   - force=true → 照常撤（用户确认过后果）；
//   - LIFO（RevertLast）不受影响——栈顶没有更大的 Seq，天然无冲突。
func TestRevertAtConflictGuard(t *testing.T) {
	svc, id := newExecProject(t)
	p, _ := svc.Resolve(id)
	path := filepath.Join(filepath.FromSlash(p.Dir), "a.txt")
	if err := os.WriteFile(path, []byte("v0\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, v := range []string{"v1\n", "v2\n"} {
		if err := svc.WriteFile(id, "a.txt", v); err != nil {
			t.Fatalf("write %q: %v", v, err)
		}
	}

	// force=false：撤 #1 会顶掉 #2 → 拒绝
	_, _, err := svc.RevertAt(id, 1, false)
	var ce *effects.ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("撤 #1 应返回 *ConflictError, got %T %v", err, err)
	}
	if ce.Seq != 1 || len(ce.Conflicts) != 1 || ce.Conflicts[0].Target.Seq != 2 {
		t.Fatalf("冲突错误内容不对: %+v", ce)
	}
	// 磁盘与栈都没动
	if got := mustRead(t, path); got != "v2\n" {
		t.Fatalf("被拒绝后磁盘不该变: %q", got)
	}
	if es, _ := svc.Effects(id, 10); len(es) != 2 {
		t.Fatalf("被拒绝后效果栈不该变: %+v", es)
	}
	if redo, _ := svc.RedoList(id, 0); len(redo) != 0 {
		t.Fatalf("被拒绝后重做栈不该有条目: %+v", redo)
	}

	// force=true：覆盖生效（这是有意的取舍，用户已确认）
	if _, _, err := svc.RevertAt(id, 1, true); err != nil {
		t.Fatalf("force 撤 #1: %v", err)
	}
	if got := mustRead(t, path); got != "v0\n" {
		t.Fatalf("force 撤 #1 应恢复 v0: %q", got)
	}

	// LIFO 不受守卫影响：撤栈顶（#2）天然无冲突，不需要 force
	svc2, id2 := newExecProject(t)
	for _, v := range []string{"v1\n", "v2\n"} {
		if err := svc2.WriteFile(id2, "a.txt", v); err != nil {
			t.Fatalf("write %q: %v", v, err)
		}
	}
	if _, _, err := svc2.RevertLast(id2); err != nil {
		t.Fatalf("LIFO 撤栈顶不该被守卫拦: %v", err)
	}
}

// TestRevertAtNoConflictNeedsNoForce 不同路径的乱序撤回没有冲突，force=false 也照常撤——
// 守卫只在真会覆盖时才拦，不能把所有乱序撤回都变成需要 force。
func TestRevertAtNoConflictNeedsNoForce(t *testing.T) {
	svc, id := newExecProject(t)
	if err := svc.WriteFile(id, "a.txt", "1"); err != nil {
		t.Fatalf("write a: %v", err)
	}
	if err := svc.WriteFile(id, "b.txt", "2"); err != nil {
		t.Fatalf("write b: %v", err)
	}
	if _, _, err := svc.RevertAt(id, 1, false); err != nil {
		t.Fatalf("不同路径的乱序撤回应放行: %v", err)
	}
}
