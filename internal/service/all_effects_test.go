package service

import (
	"testing"
	"time"

	"runlite/internal/config"
	"runlite/internal/effects"
	"runlite/internal/fsutil"
)

// TestAllEffects 钉住跨项目总览的三条规则：合并两个项目、按时间降序（Seq 是
// 项目内的，跨项目只能比时间）、每条带项目名。乱序断言用时间错开来避免同刻
// 平局分支的不确定性。
func TestAllEffects(t *testing.T) {
	svc, err := New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	base := time.Now()

	pa, err := svc.Add(AddRequest{Dir: t.TempDir(), Name: "proj-a", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add a: %v", err)
	}
	pb, err := svc.Add(AddRequest{Dir: t.TempDir(), Name: "proj-b", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add b: %v", err)
	}

	// 时间顺序：a#1 < b#1 < a#2，总览必须按这个顺序给出
	writes := []struct {
		id   string
		path string
		at   time.Time
	}{
		{pa.ID, "src/A1.java", base.Add(-2 * time.Second)},
		{pb.ID, "src/B1.java", base.Add(-1 * time.Second)},
		{pa.ID, "src/A2.java", base},
	}
	for _, w := range writes {
		if err := svc.writeEffectAt(w.id, w.path, "x\n", w.at); err != nil {
			t.Fatalf("write %s/%s: %v", w.id, w.path, err)
		}
	}

	got, err := svc.AllEffects(10, "")
	if err != nil {
		t.Fatalf("AllEffects: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("应合并 3 条, got %d: %+v", len(got), got)
	}
	wantOrder := []string{"src/A2.java", "src/B1.java", "src/A1.java"}
	for i, w := range wantOrder {
		if got[i].Path != w {
			t.Fatalf("第 %d 条 = %s, 期望 %s（时间降序）", i, got[i].Path, w)
		}
	}
	// 项目名跟着条目走，且项目内编号保留（撤回时要靠它）
	if got[0].ProjectName != "proj-a" || got[0].Seq != 2 {
		t.Fatalf("第一条应带项目名与项目内编号: %+v", got[0])
	}
	if got[1].ProjectName != "proj-b" || got[1].Seq != 1 {
		t.Fatalf("第二条应属于 proj-b: %+v", got[1])
	}

	// limit 作用于合并后的总数
	got, _ = svc.AllEffects(2, "")
	if len(got) != 2 {
		t.Fatalf("limit=2 应只留 2 条, got %d", len(got))
	}

	// 路径前缀过滤跨项目生效
	got, _ = svc.AllEffects(10, "src/")
	if len(got) != 3 {
		t.Fatalf("全部在 src/ 下应 3 条, got %d", len(got))
	}
}

// TestAllEffectsEmpty 没有任何项目/效果时返回空切片，不报错。
func TestAllEffectsEmpty(t *testing.T) {
	svc, err := New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	got, err := svc.AllEffects(20, "")
	if err != nil {
		t.Fatalf("AllEffects: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("空环境应 0 条, got %d", len(got))
	}
}

// writeEffectAt 用指定时间写一条写效果（AllEffects 的排序按 At，测试需要控制它）。
// 只走最小记账路径：写盘 + NextSeq + Push；备份/正向载荷对总览无关紧要。
func (s *Service) writeEffectAt(key, rel, content string, at time.Time) error {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return err
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if err := fsutil.Write(p.Dir, rel, content); err != nil {
		return err
	}
	seq, err := s.effects.NextSeq(p.ID)
	if err != nil {
		return err
	}
	return s.effects.Push(effects.Effect{
		Seq: seq, ProjectID: p.ID, Kind: effects.KindWrite, Path: rel, At: at,
	})
}
