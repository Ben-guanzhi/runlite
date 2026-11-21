package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// commitFile 写一个文件并提交，返回新提交的完整 hash。
func commitFile(t *testing.T, dir, rel, body, message string) string {
	t.Helper()
	writeFile(t, dir, rel, body)
	if err := Stage(dir, []string{rel}); err != nil {
		t.Fatalf("stage %s: %v", rel, err)
	}
	if err := Commit(dir, message, false); err != nil {
		t.Fatalf("commit %s: %v", message, err)
	}
	out, err := run(dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse: %v", err)
	}
	return strings.TrimSpace(out)
}

func TestTagsCreateListDelete(t *testing.T) {
	identity(t)
	dir := initRepo(t)
	if err := CreateTag(dir, "v1.0.0", "release one", ""); err != nil {
		t.Fatal(err)
	}
	if err := CreateTag(dir, "light", "", ""); err != nil {
		t.Fatal(err)
	}
	tags, err := Tags(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 2 {
		t.Fatalf("tags = %+v, want 2 条", tags)
	}
	byName := map[string]TagEntry{}
	for _, tg := range tags {
		byName[tg.Name] = tg
	}
	if tg, ok := byName["v1.0.0"]; !ok || tg.Subject != "release one" {
		t.Errorf("附注标签的说明应保留, got %+v", tg)
	}
	if _, ok := byName["light"]; !ok {
		t.Errorf("轻量标签应出现在列表里, got %+v", tags)
	}
	if err := DeleteTag(dir, "light"); err != nil {
		t.Fatal(err)
	}
	tags, _ = Tags(dir)
	if len(tags) != 1 || tags[0].Name != "v1.0.0" {
		t.Fatalf("删除后 tags = %+v", tags)
	}
	// 引用名以 '-' 开头会被 git 当成选项，必须在这里被挡住。
	if err := CreateTag(dir, "--upload-pack=x", "", ""); err == nil {
		t.Error("以 - 开头的标签名应被拒绝")
	}
}

func TestRemotesAddListRemove(t *testing.T) {
	dir := initRepo(t)
	if err := AddRemote(dir, "origin", "https://example.com/demo.git"); err != nil {
		t.Fatal(err)
	}
	remotes, err := Remotes(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(remotes) != 1 || remotes[0].Name != "origin" || remotes[0].URL != "https://example.com/demo.git" {
		t.Fatalf("remotes = %+v", remotes)
	}
	if err := RemoveRemote(dir, "origin"); err != nil {
		t.Fatal(err)
	}
	remotes, _ = Remotes(dir)
	if len(remotes) != 0 {
		t.Fatalf("删除后 remotes = %+v", remotes)
	}
}

func TestCommitDetailDiffAndFileLog(t *testing.T) {
	identity(t)
	dir := initRepo(t)
	hash := commitFile(t, dir, "src/a.txt", "one\ntwo\n", "add a")

	detail, err := CommitDetailOf(dir, hash)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Hash != hash || detail.Subject != "add a" || detail.Author != "test" {
		t.Fatalf("detail = %+v", detail)
	}
	if len(detail.Files) != 1 || detail.Files[0].Path != "src/a.txt" || detail.Files[0].Status != "added" {
		t.Fatalf("files = %+v", detail.Files)
	}

	diff, err := CommitDiff(dir, hash, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "+two") {
		t.Errorf("提交 diff 应含新增行, got %q", diff)
	}
	only, err := CommitDiff(dir, hash, "src/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(only) == "" {
		t.Error("单文件 diff 不应为空")
	}

	log, err := FileLog(dir, "src/a.txt", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(log) != 1 || log[0].Hash != hash {
		t.Fatalf("file log = %+v", log)
	}
}

func TestBlameAttributesLines(t *testing.T) {
	identity(t)
	dir := initRepo(t)
	hash := commitFile(t, dir, "app.txt", "alpha\nbeta\n", "add app")

	res, err := Blame(dir, "app.txt")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Lines) != 2 {
		t.Fatalf("blame lines = %d, want 2", len(res.Lines))
	}
	for i, ln := range res.Lines {
		if ln.Line != i+1 {
			t.Errorf("第 %d 条的行号 = %d", i+1, ln.Line)
		}
		if ln.Hash != hash {
			t.Errorf("第 %d 条 hash = %q, want %q", i+1, ln.Hash, hash)
		}
		if ln.Author != "test" || ln.Date == "" {
			t.Errorf("第 %d 条作者/日期 = %q/%q", i+1, ln.Author, ln.Date)
		}
	}
	if res.Lines[1].Text != "beta" {
		t.Errorf("第 2 行内容 = %q, want beta", res.Lines[1].Text)
	}
}

func TestResetSoftMovesIndexOnly(t *testing.T) {
	identity(t)
	dir := initRepo(t)
	commitFile(t, dir, "a.txt", "one\n", "add a")

	if err := Reset(dir, "HEAD~1", "soft"); err != nil {
		t.Fatal(err)
	}
	ws, err := Changes(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := findChange(ws, "a.txt", true); !ok || c.Status != "added" {
		t.Fatalf("soft 重置后 a.txt 应留在暂存区, changes=%+v", ws.Changes)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "a.txt"))
	if err != nil || !strings.Contains(string(raw), "one") {
		t.Fatalf("soft 重置不应动工作区, raw=%q err=%v", raw, err)
	}
	if err := Reset(dir, "HEAD", "sideways"); err == nil {
		t.Error("未知的重置模式应被拒绝")
	}
}

func TestCherryPickAndRevert(t *testing.T) {
	identity(t)
	dir := initRepo(t)
	first := commitFile(t, dir, "base.txt", "base\n", "base")
	picked := commitFile(t, dir, "feature.txt", "feature\n", "feature work")

	// 在 first 上开一个不含 picked 的分支，再把 picked 拣选过来。
	if err := CreateBranch(dir, "topic", first); err != nil {
		t.Fatal(err)
	}
	if err := CherryPick(dir, []string{picked}); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "feature.txt")); err != nil || !strings.Contains(string(raw), "feature") {
		t.Fatalf("拣选后应有 feature.txt, raw=%q err=%v", raw, err)
	}

	// 回退刚才拣选出来的提交（HEAD）：feature.txt 被删掉，且是一条新提交。
	before, _ := run(dir, "rev-list", "--count", "HEAD")
	if err := RevertCommit(dir, "HEAD"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "feature.txt")); !os.IsNotExist(err) {
		t.Errorf("回退后 feature.txt 应被删除, stat err=%v", err)
	}
	after, _ := run(dir, "rev-list", "--count", "HEAD")
	if strings.TrimSpace(before) == strings.TrimSpace(after) {
		t.Errorf("回退应生成一条新提交, count %s -> %s", before, after)
	}
}

func TestRebaseReplaysCommits(t *testing.T) {
	identity(t)
	dir := initRepo(t)
	base := commitFile(t, dir, "main.txt", "main\n", "main work")

	if err := CreateBranch(dir, "topic", base); err != nil {
		t.Fatal(err)
	}
	commitFile(t, dir, "topic.txt", "topic\n", "topic work")

	if err := Checkout(dir, "main"); err != nil {
		t.Fatal(err)
	}
	commitFile(t, dir, "later.txt", "later\n", "later work")

	if err := Rebase(dir, "topic"); err != nil {
		t.Fatal(err)
	}
	log, err := Log(dir, 10)
	if err != nil {
		t.Fatal(err)
	}
	subjects := make([]string, 0, len(log))
	for _, c := range log {
		subjects = append(subjects, c.Subject)
	}
	joined := strings.Join(subjects, "|")
	if !strings.Contains(joined, "topic work") || !strings.Contains(joined, "later work") {
		t.Fatalf("变基后历史应同时包含两边提交, got %q", joined)
	}
	if Operation(dir) != "" {
		t.Errorf("变基成功后不应残留进行中操作, got %q", Operation(dir))
	}
}

func TestMergeConflictResolveAndAbort(t *testing.T) {
	identity(t)
	dir := initRepo(t)
	commitFile(t, dir, "conflict.txt", "base\n", "base")

	if err := CreateBranch(dir, "other", ""); err != nil {
		t.Fatal(err)
	}
	commitFile(t, dir, "conflict.txt", "theirs\n", "their change")

	if err := Checkout(dir, "main"); err != nil {
		t.Fatal(err)
	}
	commitFile(t, dir, "conflict.txt", "ours\n", "our change")

	if err := Merge(dir, "other"); err == nil {
		t.Fatal("两边改同一行应该产生冲突")
	}
	if op := Operation(dir); op != "merge" {
		t.Fatalf("冲突后 Operation = %q, want merge", op)
	}
	ws, err := Changes(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ws.Conflicts == 0 || ws.Operation != "merge" {
		t.Fatalf("工作区应报告冲突与进行中的合并, ws=%+v", ws)
	}

	if err := ResolveConflict(dir, []string{"conflict.txt"}, "ours"); err != nil {
		t.Fatal(err)
	}
	ws, _ = Changes(dir)
	if ws.Conflicts != 0 {
		t.Fatalf("解决后不应还有冲突, ws=%+v", ws)
	}
	// 采用 ours 后内容和 HEAD 一致，所以暂存区里看不到差异；关键是文件确实被写回来了。
	raw, err := os.ReadFile(filepath.Join(dir, "conflict.txt"))
	if err != nil || strings.TrimSpace(string(raw)) != "ours" {
		t.Fatalf("采用 ours 后内容 = %q, err=%v", raw, err)
	}
	if err := ResolveConflict(dir, []string{"conflict.txt"}, "mine"); err == nil {
		t.Error("未知的解决方式应被拒绝")
	}

	// 冲突解决（git add）之后合并状态仍在，abort 应能整条回退。
	if err := Abort(dir, ""); err != nil {
		t.Fatalf("Abort 应能清掉合并状态: %v", err)
	}
	if op := Operation(dir); op != "" {
		t.Errorf("Abort 后 Operation = %q, want 空", op)
	}
	if err := Abort(dir, ""); err == nil {
		t.Error("没有进行中的操作时 Abort 应返回错误")
	}
}

func TestCompareBetweenRevisions(t *testing.T) {
	identity(t)
	dir := initRepo(t)
	commitFile(t, dir, "note.txt", "before\n", "before")
	commitFile(t, dir, "note.txt", "after\n", "after")

	diff, err := Compare(dir, "HEAD~1", "HEAD", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "+after") || !strings.Contains(diff, "-before") {
		t.Errorf("版本比较 diff 不对: %q", diff)
	}
	if _, err := Compare(dir, "", "", ""); err == nil {
		t.Error("空的起始版本应被拒绝")
	}
}
