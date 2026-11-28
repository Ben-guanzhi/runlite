package jdwp

// 真机测试：编译一个迷你类，用 -agentlib:jdwp 起 JVM，attach 上去打断点。
// 没有 JDK 时 skip——它证明的是协议实现，不是“这台机器有没有装 Java”。

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const demoSource = `public class Demo {
    static int add(int a, int b) {
        int sum = a + b;
        return sum;
    }
    public static void main(String[] args) {
        int total = 0;
        for (int i = 0; i < 3; i++) {
            total = add(total, i);
        }
        System.out.println("total=" + total);
    }
}
`

func TestAttachRealJVM(t *testing.T) {
	if testing.Short() {
		t.Skip("真机调试测试在 -short 下跳过")
	}
	javac, err := exec.LookPath("javac")
	if err != nil {
		t.Skip("没有 javac")
	}
	java, err := exec.LookPath("java")
	if err != nil {
		t.Skip("没有 java")
	}

	dir := t.TempDir()
	src := filepath.Join(dir, "Demo.java")
	if err := os.WriteFile(src, []byte(demoSource), 0o644); err != nil {
		t.Fatalf("写源码: %v", err)
	}
	// -g 让 class 带上 LocalVariableTable，否则“看局部变量”这段没法验证。
	build := exec.Command(javac, "-g", "Demo.java")
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("javac 失败: %v\n%s", err, out)
	}

	// 端口交给 JVM 自己选（address=...:0），从它的 "Listening ... at address: N" 里读回来：
	// 先占一个端口再关掉交给 JVM 会有竞态，失败时极难查。
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("建管道: %v", err)
	}
	defer pw.Close()
	var (
		logMu sync.Mutex
		log   strings.Builder
	)
	appendLog := func(s string) {
		logMu.Lock()
		log.WriteString(s)
		logMu.Unlock()
	}
	dumpLog := func() string {
		logMu.Lock()
		defer logMu.Unlock()
		return log.String()
	}
	portCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			line := sc.Text()
			appendLog(line + "\n")
			const marker = "Listening for transport dt_socket at address: "
			if i := strings.Index(line, marker); i >= 0 {
				port := strings.TrimSpace(line[i+len(marker):])
				select {
				case portCh <- port:
				default:
				}
			}
		}
		_, _ = io.Copy(io.Discard, pr)
	}()
	jvm := exec.Command(java, "-agentlib:jdwp=transport=dt_socket,server=y,suspend=y,address=127.0.0.1:0", "Demo")
	jvm.Dir = dir
	jvm.Stdout = pw
	jvm.Stderr = pw
	if err := jvm.Start(); err != nil {
		t.Fatalf("启动 JVM: %v", err)
	}
	var port string
	select {
	case port = <-portCh:
	case <-time.After(30 * time.Second):
		t.Fatalf("JVM 没有报出调试端口\n%s", dumpLog())
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			_ = jvm.Process.Kill()
			_ = jvm.Wait()
		}
	})

	addr := "127.0.0.1:" + port
	var c *Client
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		c, err = Dial(addr, 500*time.Millisecond)
		if err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if c == nil {
		t.Fatalf("连不上 JDWP %s: %v\nJVM 输出:\n%s", addr, err, dumpLog())
	}
	defer c.Close()

	bp, err := c.SetBreakpoint("LDemo;", 3)
	if err != nil {
		t.Fatalf("下断点: %v", err)
	}
	if !bp.Pending {
		t.Logf("注意：Demo 已加载，断点直接生效（%+v）", bp)
	}
	if err := c.Resume(); err != nil {
		t.Fatalf("恢复执行: %v", err)
	}

	var st Stop
	select {
	case st = <-c.Stops():
	case <-time.After(30 * time.Second):
		t.Fatalf("30s 内没命中断点\nJVM 输出:\n%s", dumpLog())
	}
	if st.Method != "add" {
		t.Fatalf("停在 %s.%s，期望 Demo.add\nJVM 输出:\n%s", st.ClassSig, st.Method, dumpLog())
	}
	if st.Line != 3 {
		t.Fatalf("停在第 %d 行，期望第 3 行", st.Line)
	}

	frames, err := c.Frames(st.Thread)
	if err != nil {
		t.Fatalf("读栈: %v", err)
	}
	if len(frames) == 0 || frames[0].Method != "add" || frames[0].Line != 3 {
		t.Fatalf("栈顶不对: %+v", frames)
	}

	vars, err := c.Locals(st.Thread, 0)
	if err != nil {
		t.Fatalf("读局部变量: %v", err)
	}
	seen := map[string]string{}
	for _, v := range vars {
		seen[v.Name] = v.Value
	}
	if _, ok := seen["a"]; !ok {
		t.Fatalf("没读到参数 a：%+v", vars)
	}
	if _, ok := seen["b"]; !ok {
		t.Fatalf("没读到参数 b：%+v", vars)
	}

	if err := c.Step(st.Thread, StepOver, ModStep); err != nil {
		t.Fatalf("单步: %v", err)
	}
	select {
	case st2 := <-c.Stops():
		if st2.Line != 4 || st2.Reason != "step" {
			t.Fatalf("单步后停在第 %d 行（%s），期望第 4 行", st2.Line, st2.Reason)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("单步后没停住\nJVM 输出:\n%s", dumpLog())
	}

	if err := c.ClearBreakpoint(bp); err != nil {
		t.Fatalf("清断点: %v", err)
	}
	if err := c.Resume(); err != nil {
		t.Fatalf("恢复执行: %v", err)
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- jvm.Wait() }()
	select {
	case err := <-waitDone:
		close(done)
		if err != nil {
			t.Fatalf("JVM 退出异常: %v\n%s", err, dumpLog())
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("清掉断点并恢复后 JVM 仍未结束\nJVM 输出:\n%s", dumpLog())
	}
	out := dumpLog()
	if !strings.Contains(out, "total=3") {
		t.Fatalf("JVM 输出里没有 total=3：\n%s", out)
	}
}
