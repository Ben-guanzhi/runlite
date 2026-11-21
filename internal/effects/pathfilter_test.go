package effects

import (
	"testing"
	"time"
)

// TestRecentPathFilter 钉住路径前缀过滤：前缀匹配、过滤在 limit 之前发生
// （先截 30 再过滤会把远端同路径效果丢掉）、空前缀等价于不过滤。
func TestRecentPathFilter(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)
	es := []Effect{
		{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "src/A.java"},
		{Seq: 2, ProjectID: "p", Kind: KindWrite, Path: "src/a/B.java"},
		{Seq: 3, ProjectID: "p", Kind: KindWrite, Path: "src/C.java"},
		{Seq: 4, ProjectID: "p", Kind: KindWrite, Path: "old/D.txt"},
	}
	for _, e := range es {
		if err := l.Push(e); err != nil {
			t.Fatalf("push: %v", err)
		}
	}

	got, err := l.RecentPath("p", 10, "src/")
	if err != nil {
		t.Fatalf("RecentPath: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("src/ 应有 3 条, got %d: %+v", len(got), got)
	}
	for _, e := range got {
		if !hasPrefix(e.Path, "src/") {
			t.Fatalf("过滤失效: %+v", e)
		}
	}

	// 空前缀 = 全部
	got, _ = l.RecentPath("p", 10, "")
	if len(got) != 4 {
		t.Fatalf("空前缀应返回全部 4 条, got %d", len(got))
	}

	// 过滤在 limit 之前：limit=2 仍先按路径过滤再截断
	got, _ = l.RecentPath("p", 2, "src/")
	if len(got) != 2 || got[0].Seq != 3 {
		t.Fatalf("src/ 下 limit=2 应先过滤再截断: %+v", got)
	}

	// 无匹配返回空切片而非 nil
	got, _ = l.RecentPath("p", 10, "nope/")
	if len(got) != 0 {
		t.Fatalf("无匹配应返回空, got %+v", got)
	}
}

// TestRedoListPathFilter 重做栈同样支持前缀过滤：过滤是展示层能力，
// 被过滤掉的效果仍可正常重做（RevertAt/PopRedo 不受影响）。
func TestRedoListPathFilter(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)
	now := time.Now()
	l.Push(Effect{Seq: 1, ProjectID: "p", Kind: KindWrite, Path: "src/a.java", At: now})
	l.Push(Effect{Seq: 2, ProjectID: "p", Kind: KindWrite, Path: "old/b.java", At: now})
	// 两条都乱序撤回：RemoveAt + PushRedo（保留备份、进重做栈）。
	// 不能用 Pop——Pop 是 LIFO 语义，会删备份并清空重做栈。
	if e, _, err := l.RemoveAt("p", 2); err != nil {
		t.Fatalf("remove #2: %v", err)
	} else if err := l.PushRedo(e); err != nil {
		t.Fatalf("pushRedo #2: %v", err)
	}
	if e, _, err := l.RemoveAt("p", 1); err != nil {
		t.Fatalf("remove #1: %v", err)
	} else if err := l.PushRedo(e); err != nil {
		t.Fatalf("pushRedo #1: %v", err)
	}

	got, err := l.RedoListPath("p", 10, "src/")
	if err != nil {
		t.Fatalf("RedoListPath: %v", err)
	}
	if len(got) != 1 || got[0].Path != "src/a.java" {
		t.Fatalf("src/ 过滤应只留 src/a.java: %+v", got)
	}

	// 被过滤的 old/b.java 仍可重做：过滤不影响重做能力
	rs, _ := l.RedoList("p", 0)
	if len(rs) != 2 {
		t.Fatalf("重做栈应有 2 条: %+v", rs)
	}
}

func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}
