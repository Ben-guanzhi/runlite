package main

// IDE 子命令：把 daemon 的 Spring 语义快照、诊断与补全暴露给终端和 Agent 调试。
// 它不自己解析源码——和 GUI 看到的是同一个 /ide/model。

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"runlite/internal/api"
	"runlite/internal/ide"
)

func apiChangelist(action, name, newName string, paths []string) api.ChangelistRequest {
	return api.ChangelistRequest{Action: action, Name: name, NewName: newName, Paths: paths}
}

func cmdIDE(argv []string) error {
	fs := flag.NewFlagSet("ide", flag.ExitOnError)
	line := fs.Int("line", 0, "光标所在行（complete，1-based）")
	col := fs.Int("col", 0, "光标所在列（complete，0-based）")
	lspComplete := fs.Bool("lsp", false, "complete：用 jdtls 的语义补全（未安装时回落到静态候选）")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return errors.New("用法: runlite ide <项目> [show|endpoints|beans|config|check|symbols <关键词>|complete <文件> --line N [--col N]|definition <文件> --line N|references <文件> --line N|hover <文件> --line N|diagnostics <文件>|lsp]")
	}
	key := rest[0]
	sub := "show"
	if len(rest) > 1 {
		sub = rest[1]
	}
	args := []string{}
	if len(rest) > 2 {
		args = rest[2:]
	}

	c, err := client(true)
	if err != nil {
		return err
	}

	switch sub {
	case "show":
		m, err := c.IDEModel(key)
		if err != nil {
			return err
		}
		fmt.Printf("  启动类: %s\n", firstNonEmpty(m.MainClass, "（没有找到 @SpringBootApplication）"))
		fmt.Printf("  文件 %d · 端点 %d · Bean %d · 配置属性 %d · 配置键 %d\n",
			m.Files, len(m.Endpoints), len(m.Beans), len(m.ConfigProps), len(m.ConfigKeys))
		if len(m.Dependencies) > 0 {
			fmt.Println("  依赖: " + strings.Join(m.Dependencies, ", "))
		}
		if len(m.Endpoints) > 0 {
			fmt.Println("\n  端点:")
			printEndpoints(m.Endpoints)
		}
	case "endpoints":
		m, err := c.IDEModel(key)
		if err != nil {
			return err
		}
		if len(m.Endpoints) == 0 {
			fmt.Println("  没有找到 Spring MVC 映射")
			return nil
		}
		printEndpoints(m.Endpoints)
	case "beans":
		m, err := c.IDEModel(key)
		if err != nil {
			return err
		}
		if len(m.Beans) == 0 {
			fmt.Println("  没有找到 Bean")
			return nil
		}
		for _, b := range m.Beans {
			fmt.Printf("  %-20s %-16s %s:%d\n", b.Name, b.Kind, b.File, b.Line)
		}
	case "config":
		m, err := c.IDEModel(key)
		if err != nil {
			return err
		}
		for _, cp := range m.ConfigProps {
			fmt.Printf("  %-24s %-20s %s:%d\n", cp.Prefix, cp.Class, cp.File, cp.Line)
			for _, k := range cp.Keys {
				fmt.Println("      " + k)
			}
		}
		if len(m.ConfigProps) == 0 {
			fmt.Println("  没有 @ConfigurationProperties")
		}
		if len(m.ConfigKeys) > 0 {
			fmt.Println("\n  配置键:")
			for _, k := range m.ConfigKeys {
				fmt.Printf("  %-40s %-12s %s:%d\n", k.Key, k.Source, k.File, k.Line)
			}
		}
	case "check":
		checks, err := c.IDECheck(key)
		if err != nil {
			return err
		}
		if len(checks) == 0 {
			fmt.Println("  没有发现问题")
			return nil
		}
		for _, ck := range checks {
			if ck.File != "" {
				fmt.Printf("  %-7s %s:%d  %s\n", ck.Severity, ck.File, ck.Line, ck.Message)
				continue
			}
			fmt.Printf("  %-7s %s\n", ck.Severity, ck.Message)
		}
	case "symbols":
		q := strings.Join(args, " ")
		locs, err := c.IDESymbols(key, q)
		if err != nil {
			return err
		}
		if len(locs) == 0 {
			fmt.Println("  没有匹配的符号")
			return nil
		}
		for _, l := range locs {
			fmt.Printf("  %-10s %-40s %s:%d\n", l.Kind, l.Detail, l.File, l.Line)
		}
	case "complete":
		if len(args) == 0 || *line <= 0 {
			return errors.New("用法: runlite ide <项目> complete <文件> --line N [--col N] [--lsp]")
		}
		req := ide.CompletionRequest{Path: args[0], Line: *line, Column: *col}
		var items []ide.CompletionItem
		if *lspComplete {
			res, err := c.JavaComplete(key, req)
			if err != nil {
				return err
			}
			items = res.Items
		} else {
			var err error
			items, err = c.IDEComplete(key, req)
			if err != nil {
				return err
			}
		}
		if len(items) == 0 {
			fmt.Println("  没有候选")
			return nil
		}
		for _, it := range items {
			fmt.Printf("  %-28s %-10s %s\n", it.Label, it.Kind, it.Detail)
		}
	case "definition", "references", "hover":
		// 语义级查询走 jdtls：需要 --line，缺省按第 1 行处理（悬停类查询常懒得填）。
		if len(args) == 0 {
			return fmt.Errorf("用法: runlite ide <项目> %s <文件> --line N [--col N]", sub)
		}
		req := ide.PositionRequest{Path: args[0], Line: *line, Column: *col}
		if req.Line <= 0 {
			req.Line = 1
		}
		if sub == "hover" {
			h, err := c.JavaHover(key, req)
			if err != nil {
				return err
			}
			if strings.TrimSpace(h.Text) == "" {
				fmt.Println("  这里没有可显示的文档")
				return nil
			}
			fmt.Println(h.Text)
			return nil
		}
		var locs []ide.Location
		if sub == "definition" {
			locs, err = c.JavaDefinition(key, req)
		} else {
			locs, err = c.JavaReferences(key, req)
		}
		if err != nil {
			return err
		}
		if len(locs) == 0 {
			fmt.Println("  没有找到位置（工程可能还没导入完成，或光标不在符号上）")
			return nil
		}
		for _, l := range locs {
			fmt.Printf("  %s:%d\n", l.File, l.Line)
		}
	case "diagnostics":
		if len(args) == 0 {
			return errors.New("用法: runlite ide <项目> diagnostics <文件>")
		}
		checks, err := c.JavaDiagnostics(key, args[0])
		if err != nil {
			return err
		}
		if len(checks) == 0 {
			fmt.Println("  没有诊断")
			return nil
		}
		for _, ck := range checks {
			fmt.Printf("  %-7s %s:%d  %s\n", ck.Severity, ck.File, ck.Line, ck.Message)
		}
	case "lsp":
		st, err := c.JavaStatus(key)
		if err != nil {
			return err
		}
		state := "未安装"
		if st.Available {
			state = "已安装"
			if st.Running {
				state = "运行中"
				if st.Ready {
					state = "就绪"
				}
			}
		}
		fmt.Printf("  jdtls: %s\n", state)
		if st.Exec != "" {
			fmt.Printf("  可执行文件: %s\n", st.Exec)
		}
		if st.DataDir != "" {
			fmt.Printf("  索引目录: %s\n", st.DataDir)
		}
		if st.Detail != "" {
			fmt.Printf("  说明: %s\n", st.Detail)
		}
	default:
		return fmt.Errorf("未知 ide 子命令 %q（支持 show/endpoints/beans/config/check/symbols/complete/definition/references/hover/diagnostics/lsp）", sub)
	}
	return nil
}

func printEndpoints(eps []ide.Endpoint) {
	for _, ep := range eps {
		mark := ""
		if !ep.Controller {
			mark = "  (类上没有 @Controller)"
		}
		fmt.Printf("  %-6s %-32s %-28s %s:%d%s\n", ep.Method, ep.Path, ep.Handler, ep.File, ep.Line, mark)
	}
}

func cmdChangelist(argv []string) error {
	fs := flag.NewFlagSet("changelist", flag.ExitOnError)
	rename := fs.String("rename", "", "重命名目标列表（rename 用）")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 2 {
		return errors.New("用法: runlite changelist <项目> <list|new <名字>|assign <列表> <文件...>|delete <列表>>")
	}
	key, sub := rest[0], rest[1]
	args := rest[2:]

	c, err := client(true)
	if err != nil {
		return err
	}
	var lists []ide.Changelist
	switch sub {
	case "list":
	case "new":
		if len(args) == 0 {
			return errors.New("用法: runlite changelist <项目> new <名字>")
		}
		lists, err = c.ChangelistAction(key, apiChangelist("create", args[0], "", nil))
	case "delete":
		if len(args) == 0 {
			return errors.New("用法: runlite changelist <项目> delete <列表>")
		}
		lists, err = c.ChangelistAction(key, apiChangelist("delete", args[0], "", nil))
	case "assign":
		if len(args) < 2 {
			return errors.New("用法: runlite changelist <项目> assign <列表> <文件...>")
		}
		lists, err = c.ChangelistAction(key, apiChangelist("assign", args[0], "", args[1:]))
	case "rename":
		if len(args) == 0 || *rename == "" {
			return errors.New("用法: runlite changelist <项目> rename <旧名> --rename <新名>")
		}
		lists, err = c.ChangelistAction(key, apiChangelist("rename", args[0], *rename, nil))
	default:
		return fmt.Errorf("未知 changelist 子命令 %q（支持 list/new/assign/delete/rename）", sub)
	}
	if err != nil {
		return err
	}
	if sub == "list" {
		lists, err = c.Changelists(key)
		if err != nil {
			return err
		}
	}
	for _, cl := range lists {
		fmt.Printf("  %s（%d）\n", cl.Name, len(cl.Paths))
		for _, p := range cl.Paths {
			fmt.Println("      " + p)
		}
	}
	return nil
}
