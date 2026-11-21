package main

import "testing"

// 选中上下文有代数：异步结果只允许在"项目没换、代数没动"时落地。
// 这是论文 Theorem 71（一次迭代只对一个 resolution 生效）在客户端的最小实现。
func TestSelectionEpochGuardsStaleResults(t *testing.T) {
	g := &gui{}
	g.setSelectedID("A")
	epoch, id := g.viewToken()
	if epoch != 1 || id != "A" {
		t.Fatalf("初始 token = %d/%q，想要 1/A", epoch, id)
	}

	// 轮询会反复 showDetail：同一个项目不能推进代数，否则在飞的请求永远过期。
	g.setSelectedID("A")
	if e, _ := g.viewToken(); e != epoch {
		t.Fatalf("同一项目重复选中推进了代数：%d -> %d", epoch, e)
	}
	if !g.stillCurrent(epoch, id) {
		t.Fatal("同一项目的在飞结果被判成了过期")
	}

	// 换项目：旧结果过期，更新不能被应用。
	g.setSelectedID("B")
	if g.stillCurrent(epoch, id) {
		t.Fatal("换项目后旧 token 仍然 current")
	}
	ran := false
	if g.applyIfCurrent(epoch, id, func() { ran = true }) {
		t.Fatal("旧 token 的 applyIfCurrent 返回 true")
	}
	if ran {
		t.Fatal("旧 token 的更新被执行了")
	}

	// 新项目自己的结果必须能落地。
	newEpoch, newID := g.viewToken()
	if !g.applyIfCurrent(newEpoch, newID, func() { ran = true }) || !ran {
		t.Fatal("新上下文的结果被丢掉了")
	}

	// 空项目永远不是有效上下文（避免把结果刷到空白界面）。
	if g.stillCurrent(newEpoch, "") {
		t.Fatal("空 id 被判成 current")
	}
	g.setSelectedID("")
	if v, _ := g.viewToken(); v != newEpoch+1 {
		t.Fatalf("清空选中应推进代数，实得 %d", v)
	}
}
