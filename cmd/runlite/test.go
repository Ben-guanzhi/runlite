package main

// `runlite test`：跑项目自己的测试并用解析后的报告说话。
// 有失败/错误时返回非零退出码，方便 CI 或脚本直接用。

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"runlite/internal/service"
)

func cmdTest(argv []string) error {
	fs := flag.NewFlagSet("test", flag.ExitOnError)
	filter := fs.String("filter", "", "只跑匹配的测试（Class 或 Class#method）")
	if err := parseFlags(fs, argv); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return errors.New("用法: runlite test <项目> [--filter Class#method]")
	}
	c, err := client(true)
	if err != nil {
		return err
	}
	out, err := c.RunTests(rest[0], *filter)
	if out != nil && out.Report != nil {
		printTestOutcome(out)
	}
	if err != nil {
		return err
	}
	if !out.Report.Passed {
		return fmt.Errorf("测试失败：%d 失败 / %d 错误（共 %d）", out.Report.Failures, out.Report.Errors, out.Report.Tests)
	}
	return nil
}

func printTestOutcome(out *service.TestOutcome) {
	r := out.Report
	if out.Command != "" {
		fmt.Printf("  命令: %s\n", out.Command)
	}
	if out.State != "" {
		fmt.Printf("  状态: %s\n", out.State)
	}
	if r.Tests == 0 {
		fmt.Println("  没有测试用例")
		return
	}
	fmt.Printf("  测试 %d · 失败 %d · 错误 %d · 跳过 %d · %.2fs\n",
		r.Tests, r.Failures, r.Errors, r.Skipped, r.Time)
	for _, c := range r.Cases {
		if c.Status == "failed" || c.Status == "error" {
			name := c.Name
			if c.Class != "" {
				name = c.Class + "#" + c.Name
			}
			msg := c.Message
			if msg == "" {
				msg = c.Status
			}
			fmt.Printf("  %-7s %s  %s\n", strings.ToUpper(c.Status), name, msg)
		}
	}
}
