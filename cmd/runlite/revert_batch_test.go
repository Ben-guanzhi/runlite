package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runlite/internal/api"
	"runlite/internal/config"
	"runlite/internal/service"
)

// startBatchDaemon 在测试进程内起真实 daemon（与 tui/gui 的 e2e 助手同构），
// 返回客户端。批量撤回的每一步都要穿过真实服务层落盘，mock 会把"撤到一半失败"
// 这类语义全部抹掉。
// startBatchDaemon 在测试进程内起真实 daemon（与 tui/gui 的 e2e 助手同构），
// 返回客户端。批量撤回的每一步都要穿过真实服务层落盘，mock 会把"撤到一半失败"
// 这类语义全部抹掉。home 传空时用临时目录。
func startBatchDaemon(t *testing.T) (*api.Client, *service.Service) {
	t.Helper()
	return startBatchDaemonIn(t, t.TempDir())
}

// startBatchDaemonIn 在指定主目录下起 daemon——CLI 的 client() 靠 daemon.json
// 找 daemon，所以 home 必须与 RUNLITE_HOME 一致。
func startBatchDaemonIn(t *testing.T, home string) (*api.Client, *service.Service) {
	t.Helper()
	svc, err := service.New(config.For(home))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	token := api.NewToken()
	srv := api.New(svc, token)
	port, err := srv.Listen(0)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	c := api.NewClient(&config.DaemonInfo{
		PID: 0, Port: port, Token: token,
		Exe: "test", Started: time.Now().Format(time.RFC3339),
	})
	// 写 daemon.json：CLI 的 client() 靠它找到 daemon（否则会去 spawn 一个真的）。
	// PID 填 0 表示"没有对应进程"——daemon.Client 判活时不会误当成正在启动的 daemon。
	if err := config.WriteDaemonInfo(config.For(home).Daemon, &config.DaemonInfo{
		PID: 0, Port: port, Token: token,
		Exe: "test", Started: time.Now().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("写 daemon.json: %v", err)
	}
	// 不 Serve 起来客户端会永远等响应——这个坑与 tui/gui 的助手同款。
	go srv.Serve()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return c, svc
}

// parseSeqSpec 是 revertBatch 的参数解析段；抽出来单测比抓 stdout 稳。
// （revertBatch 本体直接打印，解析错误必须在发任何请求之前暴露。）
func TestParseSeqSpec(t *testing.T) {
	cases := []struct {
		spec string
		want []int64
		ok   bool
	}{
		{"1", []int64{1}, true},
		{"3,1,2", []int64{3, 2, 1}, true}, // 降序
		{" 2 , 1 ", []int64{2, 1}, true},  // 容忍空格
		{"", nil, false},
		{"0", nil, false},     // 0 是 LIFO 专用，批量里无意义
		{"-1", nil, false},    // 负数
		{"1,,2", nil, false},  // 空项
		{"1,x", nil, false},   // 非数字
		{"1,1", nil, false},   // 重复
		{"1,2,1", nil, false}, // 重复（后面）
	}
	for _, c := range cases {
		got, err := parseSeqSpec(c.spec)
		if c.ok && err != nil {
			t.Fatalf("parseSeqSpec(%q) 应成功, err=%v", c.spec, err)
		}
		if !c.ok && err == nil {
			t.Fatalf("parseSeqSpec(%q) 应失败", c.spec)
		}
		if c.ok {
			if len(got) != len(c.want) {
				t.Fatalf("parseSeqSpec(%q) = %v, want %v", c.spec, got, c.want)
			}
			for i := range c.want {
				if got[i] != c.want[i] {
					t.Fatalf("parseSeqSpec(%q) = %v, want %v（降序）", c.spec, got, c.want)
				}
			}
		}
	}
}

// TestRevertBatchE2E 批量撤回穿过真实服务层：写 3 个文件，批量撤 #1、#3，
// A/C 消失、B 保留；重做栈按撤回次序拿到 #3、#1。
func TestRevertBatchE2E(t *testing.T) {
	c, svc := startBatchDaemon(t)
	dir := t.TempDir()
	p, err := svc.Add(service.AddRequest{Dir: dir, Name: "batch-cli", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	for _, name := range []string{"A.txt", "B.txt", "C.txt"} {
		if err := svc.WriteFile(p.ID, name, "x\n"); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	seqs, err := parseSeqSpec("3,1") // 故意乱序输入，期望降序执行
	if err != nil {
		t.Fatalf("parseSeqSpec: %v", err)
	}
	undone, err := revertAll(c, p.ID, seqs, true) // force：不同路径，本无冲突；测试验的是批量机制
	if err != nil {
		t.Fatalf("revertAll: %v", err)
	}
	if len(undone) != 2 || undone[0] != 3 || undone[1] != 1 {
		t.Fatalf("撤回次序应为 [3 1], got %v", undone)
	}
	for name, gone := range map[string]bool{"A.txt": true, "C.txt": true, "B.txt": false} {
		assertFile(t, dir, name, gone)
	}
	es, err := c.Effects(p.ID, 10)
	if err != nil {
		t.Fatalf("effects: %v", err)
	}
	if len(es.Effects) != 1 || es.Effects[0].Seq != 2 {
		t.Fatalf("效果栈应只剩 B#2: %+v", es.Effects)
	}
	if len(es.Redo) != 2 {
		t.Fatalf("重做栈应拿到 2 条: %+v", es.Redo)
	}
}

// TestRevertBatchStopsOnError 钉住"撤到一半失败要停并报告"：列表里带一个不存在的
// 编号，前面合法的已经撤了，错误信息必须带"已撤 N 条"，不能假装整批失败。
func TestRevertBatchStopsOnError(t *testing.T) {
	c, svc := startBatchDaemon(t)
	dir := t.TempDir()
	p, err := svc.Add(service.AddRequest{Dir: dir, Name: "batch-partial", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	for _, name := range []string{"A.txt", "B.txt"} {
		if err := svc.WriteFile(p.ID, name, "x\n"); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	// [9 不存在, 2, 1]：#9 第一条就失败，#2、#1 不该被动。
	_, err = revertAll(c, p.ID, []int64{9, 2, 1}, false)
	if err == nil || !strings.Contains(err.Error(), "已撤 0 条") {
		t.Fatalf("首条失败应报 已撤 0 条, err=%v", err)
	}
	// 两条都还在。
	for _, name := range []string{"A.txt", "B.txt"} {
		assertFile(t, dir, name, false)
	}

	// [2, 9]：#2 撤掉（B.txt 消失），#9 失败报 已撤 1 条；A.txt（#1）没撤应还在。
	_, err = revertAll(c, p.ID, []int64{2, 9}, false)
	if err == nil || !strings.Contains(err.Error(), "已撤 1 条") {
		t.Fatalf("第二条失败应报 已撤 1 条, err=%v", err)
	}
	assertFile(t, dir, "A.txt", false)
	assertFile(t, dir, "B.txt", true)
}

// TestRevertBatchPartialThenConflict 钉住"部分成功后撞冲突"的重试路径：
// 批量 [2, 1] 里 #2 先撤掉，#1 因同路径被拒——错误必须给出**剩下没撤的**编号，
// 让用户能拿 --seq 1 --force 直接重试，而不是重跑整批撞"不存在的效果"。
func TestRevertBatchPartialThenConflict(t *testing.T) {
	c, svc := startBatchDaemon(t)
	dir := t.TempDir()
	p, err := svc.Add(service.AddRequest{Dir: dir, Name: "batch-conflict", Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	// 同路径三次写：#1 v0→v1，#2 v1→v2，#3 v2→v3
	if err := os.WriteFile(filepath.Join(dir, "same.txt"), []byte("v0\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, v := range []string{"v1\n", "v2\n", "v3\n"} {
		if err := svc.WriteFile(p.ID, "same.txt", v); err != nil {
			t.Fatalf("write %q: %v", v, v)
		}
	}

	// [3, 1]：#3 是栈顶、无冲突先撤；#1 还有 #2 在同路径上 → 撞冲突被拒。
	undone, err := revertAll(c, p.ID, []int64{3, 1}, false)
	if err == nil {
		t.Fatal("撞冲突应报错")
	}
	if len(undone) != 1 || undone[0] != 3 {
		t.Fatalf("应已撤 #3, got %v", undone)
	}
	msg := err.Error()
	if !strings.Contains(msg, "还剩 [1]") {
		t.Fatalf("错误应给出剩余编号 [1]: %q", msg)
	}
	if !strings.Contains(msg, "--force") {
		t.Fatalf("错误应引导 --force 重试: %q", msg)
	}
	// 按提示重试剩下的 #1，加 force 应成功
	undone2, err := revertAll(c, p.ID, []int64{1}, true)
	if err != nil {
		t.Fatalf("重试剩余 #1: %v", err)
	}
	if len(undone2) != 1 || undone2[0] != 1 {
		t.Fatalf("重试应撤掉 #1: %v", undone2)
	}
	// 磁盘回到 v0
	if got := mustReadFile(t, filepath.Join(dir, "same.txt")); got != "v0\n" {
		t.Fatalf("最终内容应回到 v0: %q", got)
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// TestRevertBatchSingleValueRejected 逗号列表里的 0 与空串在发请求前就被拒绝：
// 0 是单条 LIFO 的语义，混进批量会让用户以为"再加一条撤栈顶"。
func TestRevertBatchSingleValueRejected(t *testing.T) {
	for _, spec := range []string{"0,1", "1,0", "", "1,,2", "x,1"} {
		if _, err := parseSeqSpec(spec); err == nil {
			t.Fatalf("parseSeqSpec(%q) 应失败", spec)
		}
	}
}

func assertFile(t *testing.T, dir, name string, gone bool) {
	t.Helper()
	if gone {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s 应已删除, err=%v", name, err)
		}
		return
	}
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		t.Fatalf("%s 应保留, err=%v", name, err)
	}
}
