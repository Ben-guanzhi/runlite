package service

// 测试运行：用项目自己的构建命令跑一遍 test，再解析报告。
//
// 复用 proc.Manager 的一次性任务通道（和打包同一条路），所以日志、退出码、
// 历史记录与其它运行一致；测试不在 runlite 里实现 JUnit，框架仍是项目自己的。

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"runlite/internal/proc"
	"runlite/internal/project"
	"runlite/internal/testrun"
)

// TestOutcome 是一次测试运行的结论：报告 + 进程状态 + 实际命令。
type TestOutcome struct {
	Report  *testrun.Report `json:"report"`
	State   string          `json:"state"`
	RunID   string          `json:"runId"`
	Command string          `json:"command,omitempty"`
}

const testRunTimeout = 10 * time.Minute

// RunTests 同步跑测试并解析报告。Filter 形如 TestClass 或 TestClass#method。
func (s *Service) RunTests(key, filter string) (*TestOutcome, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, err
	}
	cfg, err := testConfig(p, filter)
	if err != nil {
		return nil, err
	}
	run, err := s.mgr.Start(proc.StartSpec{Project: p, Config: cfg})
	if err != nil {
		return nil, err
	}
	done := s.waitOneShot(p.ID, run.ID, testRunTimeout)
	rep, perr := testrun.Parse(filepath.FromSlash(p.Dir), run.StartedAt.Add(-2*time.Second))
	if perr != nil {
		return nil, perr
	}
	out := &TestOutcome{Report: rep, State: string(done.State), RunID: run.ID, Command: done.Cmd}
	if len(rep.Suites) == 0 {
		// 没有报告最常见的两个原因：编译失败，或工程里根本没有测试。
		if done.State == proc.StateFailed || done.State == proc.StateZombie {
			return out, fmt.Errorf("测试进程结束状态是 %s，且没有找到报告（常见原因：编译失败；命令：%s）", done.State, done.Cmd)
		}
		return out, fmt.Errorf("没有找到测试报告：工程里可能没有测试，或测试框架没有输出 JUnit XML")
	}
	return out, nil
}

// waitOneShot 等一次性任务退出；超时返回当前状态，由调用方解释。
func (s *Service) waitOneShot(projectID, runID string, timeout time.Duration) *proc.Run {
	deadline := time.Now().Add(timeout)
	for {
		r, ok := s.mgr.Get(projectID)
		if !ok {
			return &proc.Run{RunInfo: proc.RunInfo{ID: runID, State: proc.StateStopped}}
		}
		if r.ID != runID || !r.State.Active() || time.Now().After(deadline) {
			return r
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// testConfig 生成一次性测试配置。Maven 的 -D 选项要放在 goal 前面，Gradle 的
// --tests 要放在任务后面——两者顺序不同，所以 Gradle 的过滤直接拼进 Task。
func testConfig(p *project.Project, filter string) (*project.LaunchConfig, error) {
	filter = strings.TrimSpace(filter)
	cfg := &project.LaunchConfig{ID: "test", Label: "测试", Build: true}
	switch p.Kind {
	case project.KindMaven:
		cfg.Task = "test"
		cfg.Label = "mvn test"
		if filter != "" {
			cfg.Args = []string{"-Dtest=" + filter, "-DfailIfNoTests=false"}
			cfg.Label = "mvn -Dtest=" + filter + " test"
		}
	case project.KindGradle:
		cfg.Task = "test"
		cfg.Label = "gradlew test"
		if filter != "" {
			cfg.Task = "test --tests " + filter
			cfg.Label = "gradlew test --tests " + filter
		}
	default:
		return nil, fmt.Errorf("项目 %s 不是 Maven/Gradle 工程，无法运行测试", p.Name)
	}
	return cfg, nil
}
