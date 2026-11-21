package daemon

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"runlite/internal/config"
)

// TestPreferredPort 端口解析：默认固定端口（daemon.json 丢了也能重连），
// RUNLITE_PORT 可覆盖，但非法值要退回默认——否则一个手误的端口会让所有客户端
// 连不上，还看不出为什么。
func TestPreferredPort(t *testing.T) {
	t.Setenv("RUNLITE_PORT", "")
	if got := PreferredPort(); got != defaultPort {
		t.Fatalf("默认端口 = %d, want %d", got, defaultPort)
	}
	t.Setenv("RUNLITE_PORT", "63001")
	if got := PreferredPort(); got != 63001 {
		t.Fatalf("RUNLITE_PORT 覆盖失败, got %d", got)
	}
	for _, bad := range []string{"abc", "0", "-1", "65536", "999999"} {
		t.Setenv("RUNLITE_PORT", bad)
		if got := PreferredPort(); got != defaultPort {
			t.Fatalf("非法端口 %q 应退回默认, got %d", bad, got)
		}
	}
}

// TestSameHome 主目录比较要容忍正反斜杠与大小写差异：RUNLITE_HOME 由不同客户端
// 传进来时写法可能不同，直接比字符串会把同一个目录说成两个，让用户对着一个
// 并不存在的"端口冲突"找半天。
func TestSameHome(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{`C:\runlite`, `C:\runlite`, true},
		{`C:\runlite`, `C:/runlite`, true},          // 正反斜杠
		{`C:\runlite`, `C:\RunLite`, true},          // 大小写
		{`C:\runlite`, `C:\runlite\`, true},         // 末尾斜杠
		{`C:\runlite`, `C:\runlite\effects`, false}, // 子目录不是同一个
		{`C:\runlite`, `D:\runlite`, false},         // 不同盘
		{`/home/u/.runlite`, `/home/u/.runlite`, true},
	}
	for _, c := range cases {
		if got := sameHome(c.a, c.b); got != c.want {
			t.Errorf("sameHome(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// freePort 拿一个当前空闲的端口（监听后立即释放）。
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

// TestForeignDaemonNoListener 端口上没人时返回空串（没有冲突）。
// 用一个空闲端口，避免撞到本机真实 daemon。
func TestForeignDaemonNoListener(t *testing.T) {
	t.Setenv("RUNLITE_PORT", strconv.Itoa(freePort(t)))
	paths := config.For(t.TempDir())
	if msg := foreignDaemon(paths); msg != "" {
		t.Fatalf("空闲端口不该报冲突: %q", msg)
	}
}

// TestClientNoDaemonNoAutoStart 没有 daemon.json 且不允许自动拉起时，
// 要给出可操作的错误（提示先 daemon start），而不是静默失败或去拉一个。
func TestClientNoDaemonNoAutoStart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNLITE_HOME", home)
	t.Setenv("RUNLITE_PORT", strconv.Itoa(freePort(t)))

	called := false
	c, err := Client(`C:\never\runlite.exe`, false, func(string, *config.Paths) error {
		called = true
		return nil
	})
	if err == nil {
		t.Fatal("没有 daemon 且 autoStart=false 该报错")
	}
	if c != nil {
		t.Fatal("报错时不该返回可用客户端")
	}
	if called {
		t.Fatal("autoStart=false 不该调用 spawn")
	}
}

// TestSpawnLogsToHome Spawn 会把 daemon 输出写进 home/daemon.log。
// 这里用一个立刻退出的假 exe（Windows 用 cmd，Unix 用 true）验证目录与日志
// 真的被创建——真实拉起由 build.ps1 的 GUI/TUI 启动验收覆盖。
func TestSpawnLogsToHome(t *testing.T) {
	home := t.TempDir()
	paths := config.For(home)

	exe := "true"
	if runtime.GOOS == "windows" {
		exe = "cmd" // cmd daemon exec：cmd 找不到 daemon 会立刻退出，Start 仍然成功
	}
	if err := Spawn(exe, paths); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	// home 目录与日志文件必须存在
	if st, err := os.Stat(home); err != nil || !st.IsDir() {
		t.Fatalf("Spawn 应创建 home 目录, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "daemon.log")); err != nil {
		t.Fatalf("Spawn 应创建 daemon.log: %v", err)
	}
}
