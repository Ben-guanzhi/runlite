package git

import (
	"strings"
	"testing"
)

const conflicted = `before
<<<<<<< HEAD
ours line
=======
theirs line
>>>>>>> feature
middle
<<<<<<< HEAD
a1
a2
||||||| base
b1
=======
c1
>>>>>>> other
after
`

func TestParseConflicts(t *testing.T) {
	cf := ParseConflicts("f.txt", conflicted)
	if len(cf.Blocks) != 2 {
		t.Fatalf("冲突块 = %d, 期望 2: %+v", len(cf.Blocks), cf.Blocks)
	}
	first, second := cf.Blocks[0], cf.Blocks[1]
	if first.Line != 2 || first.Ours != "ours line" || first.Theirs != "theirs line" || first.HasBase {
		t.Errorf("第一块 = %+v", first)
	}
	if first.OursLabel != "HEAD" || first.TheirsLabel != "feature" {
		t.Errorf("标签 = %q/%q", first.OursLabel, first.TheirsLabel)
	}
	if second.Line != 8 || second.Ours != "a1\na2" || second.Base != "b1" || second.Theirs != "c1" || !second.HasBase {
		t.Errorf("第二块 = %+v", second)
	}
}

func TestParseConflictsCleanFile(t *testing.T) {
	cf := ParseConflicts("f.txt", "no conflicts here\n")
	if len(cf.Blocks) != 0 {
		t.Fatalf("干净文件被解析出冲突: %+v", cf.Blocks)
	}
}

func TestResolveConflicts(t *testing.T) {
	got, remaining, err := ResolveConflicts(conflicted, []string{ChoiceOurs, ChoiceBoth})
	if err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("剩余冲突 = %d", remaining)
	}
	want := "before\nours line\nmiddle\na1\na2\nc1\nafter\n"
	if got != want {
		t.Errorf("解决结果 = %q, 期望 %q", got, want)
	}
}

func TestResolveConflictsSkipKeepsMarkers(t *testing.T) {
	got, remaining, err := ResolveConflicts(conflicted, []string{ChoiceTheirs, ChoiceSkip})
	if err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("剩余冲突 = %d, 期望 1", remaining)
	}
	if !strings.Contains(got, "theirs line") || !strings.Contains(got, "<<<<<<< HEAD") {
		t.Errorf("结果 = %q", got)
	}
}

func TestResolveConflictsChoiceCountMismatch(t *testing.T) {
	if _, _, err := ResolveConflicts(conflicted, []string{ChoiceOurs}); err == nil {
		t.Fatal("选择数不匹配应该报错")
	}
	if _, _, err := ResolveConflicts(conflicted, []string{ChoiceOurs, "mine"}); err == nil {
		t.Fatal("非法选择应该报错")
	}
}

// TestResolveConflictsCRLF 保留原文件的换行风格：Windows 工程不能被悄悄改成 LF。
func TestResolveConflictsCRLF(t *testing.T) {
	crlf := strings.ReplaceAll(conflicted, "\n", "\r\n")
	got, remaining, err := ResolveConflicts(crlf, []string{ChoiceOurs, ChoiceTheirs})
	if err != nil || remaining != 0 {
		t.Fatalf("err=%v remaining=%d", err, remaining)
	}
	if strings.Contains(got, "\n") && !strings.Contains(got, "\r\n") {
		t.Error("CRLF 文件被改成了 LF")
	}
	if strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\n") {
		t.Error("结果里混进了裸 LF")
	}
}
