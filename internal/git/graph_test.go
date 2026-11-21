package git

import "testing"

func TestAssignLanesLinear(t *testing.T) {
	nodes := []GraphNode{
		{Hash: "c3", Parents: []string{"c2"}},
		{Hash: "c2", Parents: []string{"c1"}},
		{Hash: "c1"},
	}
	AssignLanes(nodes)
	for i, n := range nodes {
		if n.Lane != 0 {
			t.Errorf("第 %d 个提交 lane = %d, 线性历史应为 0", i, n.Lane)
		}
		if n.Graph != "*" {
			t.Errorf("第 %d 个提交 graph = %q, 期望 *", i, n.Graph)
		}
	}
}

func TestAssignLanesMergeCollapsesBranch(t *testing.T) {
	// d、c 都基于 b，b 基于 a：c 在第二车道，遇到 b 时并回第 0 车道。
	nodes := []GraphNode{
		{Hash: "d", Parents: []string{"b"}},
		{Hash: "c", Parents: []string{"b"}},
		{Hash: "b", Parents: []string{"a"}},
		{Hash: "a"},
	}
	AssignLanes(nodes)
	wantLanes := []int{0, 1, 0, 0}
	for i, want := range wantLanes {
		if nodes[i].Lane != want {
			t.Errorf("%s lane = %d, 期望 %d", nodes[i].Hash, nodes[i].Lane, want)
		}
	}
	if nodes[1].Graph != "| *" {
		t.Errorf("分支行 graph = %q, 期望 \"| *\"（c 在第二车道）", nodes[1].Graph)
	}
}

func TestGraphReadsRealHistory(t *testing.T) {
	dir := initRepo(t)
	identity(t)
	writeFile(t, dir, "a.txt", "1")
	commitFile(t, dir, "a.txt", "2", "second")
	nodes, err := Graph(dir, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) == 0 {
		t.Fatal("没有提交")
	}
	if nodes[0].Subject != "second" || nodes[0].Hash == "" || nodes[0].Graph == "" {
		t.Errorf("首个节点 = %+v", nodes[0])
	}
}
