package main

// `runlite debug`：JDWP 调试的终端入口。
//
// 目标是已经在 JDWP 端口上等着的 JVM（IDEA 的 Remote JVM Debug 同一件事）；
// runlite 不替你启动带调试参数的服务，避免把“调试会话”和“运行生命周期”缠在一起。

import (
	"errors"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"

	"runlite/internal/service"
)

func cmdDebug(argv []string) error {
	if len(argv) < 2 {
		return errors.New("用法: runlite debug <项目> <attach --port N|status|break <文件>:<行>|breakpoints|clear|resume|step [--kind over]|stack|locals [--frame N]|wait|detach>")
	}
	key, sub := argv[0], argv[1]
	rest := argv[2:]

	fs := flag.NewFlagSet("debug "+sub, flag.ExitOnError)
	port := fs.Int("port", 0, "attach：JDWP 端口")
	host := fs.String("host", "127.0.0.1", "attach：JDWP 主机")
	line := fs.Int("line", 0, "break：行号（也可以用 文件:行）")
	kind := fs.String("kind", "over", "step：into/over/out")
	frame := fs.Int("frame", 0, "locals：栈帧下标")
	timeout := fs.Int("timeout", 30, "wait：最多等多少秒")
	if err := parseFlags(fs, rest); err != nil {
		return err
	}
	args := fs.Args()

	c, err := client(true)
	if err != nil {
		return err
	}

	switch sub {
	case "attach":
		if *port <= 0 {
			return errors.New("用法: runlite debug <项目> attach --port N [--host 127.0.0.1]")
		}
		st, err := c.DebugAttach(key, *port, *host)
		if err != nil {
			return err
		}
		printDebugStatus(st)
	case "status":
		st, err := c.DebugStatus(key)
		if err != nil {
			return err
		}
		printDebugStatus(st)
	case "break":
		path, ln, err := parseBreakArg(args, *line)
		if err != nil {
			return err
		}
		st, err := c.DebugBreak(key, path, ln)
		if err != nil {
			return err
		}
		printDebugStatus(st)
	case "breakpoints":
		st, err := c.DebugStatus(key)
		if err != nil {
			return err
		}
		printBreakpoints(st)
	case "clear":
		st, err := c.DebugClearBreakpoints(key)
		if err != nil {
			return err
		}
		fmt.Println("  已清除全部断点")
		printBreakpoints(st)
	case "resume":
		st, err := c.DebugResume(key)
		if err != nil {
			return err
		}
		fmt.Println("  已恢复执行")
		printDebugStatus(st)
	case "step":
		st, err := c.DebugStep(key, *kind)
		if err != nil {
			return err
		}
		fmt.Printf("  已单步（%s）并恢复执行\n", *kind)
		printDebugStatus(st)
	case "stack":
		frames, err := c.DebugStack(key)
		if err != nil {
			return err
		}
		if len(frames) == 0 {
			fmt.Println("  空栈")
			return nil
		}
		for _, f := range frames {
			fmt.Printf("  #%-2d %s.%s(%s:%d)\n", f.Index, sigClassName(f.ClassSig), f.Method, sigSourceFile(f.ClassSig), f.Line)
		}
	case "locals":
		vars, err := c.DebugLocals(key, *frame)
		if err != nil {
			return err
		}
		if len(vars) == 0 {
			fmt.Println("  没有可见的局部变量（可能编译时没带 -g）")
			return nil
		}
		for _, v := range vars {
			fmt.Printf("  %-20s %-28s = %s\n", v.Name, v.Type, v.Value)
		}
	case "wait":
		st, err := c.DebugWait(key, time.Duration(*timeout)*time.Second)
		if err != nil {
			return err
		}
		fmt.Println("  已停住")
		printDebugStatus(st)
	case "detach":
		if err := c.DebugDetach(key); err != nil {
			return err
		}
		fmt.Println("  已断开调试连接（目标 JVM 继续运行）")
	default:
		return fmt.Errorf("未知 debug 子命令 %q（支持 attach/status/break/breakpoints/clear/resume/step/stack/locals/wait/detach）", sub)
	}
	return nil
}

func parseBreakArg(args []string, line int) (string, int, error) {
	if line > 0 {
		if len(args) == 0 {
			return "", 0, errors.New("用法: runlite debug <项目> break <文件> --line N，或 break <文件>:<行>")
		}
		return args[0], line, nil
	}
	if len(args) == 0 {
		return "", 0, errors.New("用法: runlite debug <项目> break <文件>:<行>")
	}
	spec := args[0]
	i := strings.LastIndex(spec, ":")
	if i <= 0 || i == len(spec)-1 {
		return "", 0, errors.New("用法: runlite debug <项目> break <文件>:<行>（Windows 盘符路径也支持）")
	}
	n, err := strconv.Atoi(spec[i+1:])
	if err != nil || n <= 0 {
		return "", 0, errors.New("断点行号必须是正整数")
	}
	return spec[:i], n, nil
}

func printDebugStatus(st *service.DebugStatus) {
	if st == nil {
		fmt.Println("  （没有状态）")
		return
	}
	if !st.Attached {
		fmt.Println("  未连接调试会话")
		if st.Detail != "" {
			fmt.Println("  " + st.Detail)
		}
		return
	}
	fmt.Printf("  调试连接: %s\n", st.Address)
	if st.Stopped && st.Stop != nil {
		fmt.Printf("  已停住: %s.%s  行 %d（%s）\n",
			sigClassName(st.Stop.ClassSig), st.Stop.Method, st.Stop.Line, st.Stop.Reason)
	} else {
		fmt.Println("  运行中（未停住）")
	}
	if st.Detail != "" {
		fmt.Println("  " + st.Detail)
	}
	printBreakpoints(st)
}

func printBreakpoints(st *service.DebugStatus) {
	if st == nil || len(st.Breakpoints) == 0 {
		return
	}
	fmt.Printf("\n  断点（%d）:\n", len(st.Breakpoints))
	for _, b := range st.Breakpoints {
		state := "已设"
		if b.Pending {
			state = "等类加载"
		} else if b.Reason != "" {
			state = "失败: " + b.Reason
		}
		fmt.Printf("  %-7s %s:%d  %s\n", state, b.Path, b.Line, b.Method)
	}
}

// sigClassName 把 "Lcom/demo/App;" 变成 "com.demo.App"；不是对象签名就原样返回。
func sigClassName(sig string) string {
	if strings.HasPrefix(sig, "L") && strings.HasSuffix(sig, ";") && len(sig) > 2 {
		return strings.ReplaceAll(sig[1:len(sig)-1], "/", ".")
	}
	return sig
}

// sigSourceFile 从类签名推源码文件名（Lcom/demo/App$Inner; → App.java）。
func sigSourceFile(sig string) string {
	name := sigClassName(sig)
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	if i := strings.Index(name, "$"); i >= 0 {
		name = name[:i]
	}
	if name == "" {
		return "?"
	}
	return name + ".java"
}
