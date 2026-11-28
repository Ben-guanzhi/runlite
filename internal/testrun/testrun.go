// Package testrun 解析 JUnit XML 报告（Maven surefire / Gradle 的
// build/test-results/test 是同一套 schema）。
//
// 它只读文件、不启动进程：测试由 service 用项目自己的构建命令跑，跑完再把
// 报告交回这里。这样“跑”与“读结果”分开，解析逻辑可以单独测。
package testrun

import (
	"encoding/xml"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type Suite struct {
	Name     string  `json:"name"`
	File     string  `json:"file"`
	Tests    int     `json:"tests"`
	Failures int     `json:"failures"`
	Errors   int     `json:"errors"`
	Skipped  int     `json:"skipped"`
	Time     float64 `json:"time"`
}

type Case struct {
	Suite   string  `json:"suite"`
	Name    string  `json:"name"`
	Class   string  `json:"class,omitempty"`
	Time    float64 `json:"time"`
	Status  string  `json:"status"` // passed / failed / error / skipped
	Message string  `json:"message,omitempty"`
}

type Report struct {
	Dir      string  `json:"dir"`
	Command  string  `json:"command,omitempty"`
	Suites   []Suite `json:"suites,omitempty"`
	Cases    []Case  `json:"cases,omitempty"`
	Tests    int     `json:"tests"`
	Failures int     `json:"failures"`
	Errors   int     `json:"errors"`
	Skipped  int     `json:"skipped"`
	Time     float64 `json:"time"`
	Passed   bool    `json:"passed"`
}

// Parse 在 dir 下找本次运行（since 之后修改过）的报告文件。since 为零表示全都算。
func Parse(dir string, since time.Time) (*Report, error) {
	dirs, err := reportDirs(dir)
	if err != nil {
		return nil, err
	}
	rep := &Report{Dir: filepath.ToSlash(dir)}
	seen := map[string]bool{}
	for _, rd := range dirs {
		entries, err := os.ReadDir(rd)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasPrefix(name, "TEST-") || !strings.HasSuffix(name, ".xml") {
				continue
			}
			full := filepath.Join(rd, name)
			if !since.IsZero() {
				if st, err := e.Info(); err != nil || st.ModTime().Before(since.Add(-2*time.Second)) {
					continue
				}
			}
			if seen[full] {
				continue
			}
			seen[full] = true
			if err := parseFile(full, rep); err != nil {
				// 单个损坏的报告不该让整次结果消失；跳过并在 Cases 里不体现。
				continue
			}
		}
	}
	sort.SliceStable(rep.Suites, func(i, j int) bool { return rep.Suites[i].Name < rep.Suites[j].Name })
	sort.SliceStable(rep.Cases, func(i, j int) bool {
		if rep.Cases[i].Suite != rep.Cases[j].Suite {
			return rep.Cases[i].Suite < rep.Cases[j].Suite
		}
		return rep.Cases[i].Name < rep.Cases[j].Name
	})
	rep.Passed = rep.Tests > 0 && rep.Failures == 0 && rep.Errors == 0
	return rep, nil
}

// reportDirs 找所有 surefire / Gradle 测试报告目录。遍历时跳过 .git 之类，
// 但保留 target 与 build——报告就在里面。
func reportDirs(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		switch d.Name() {
		case ".git", "node_modules", ".idea", ".gradle":
			return fs.SkipDir
		}
		slash := filepath.ToSlash(p)
		if strings.HasSuffix(slash, "target/surefire-reports") || strings.HasSuffix(slash, "build/test-results/test") {
			out = append(out, p)
			return fs.SkipDir
		}
		return nil
	})
	return out, err
}

type xmlCase struct {
	Name      string     `xml:"name,attr"`
	Classname string     `xml:"classname,attr"`
	Time      float64    `xml:"time,attr"`
	Failure   *xmlDetail `xml:"failure"`
	Error     *xmlDetail `xml:"error"`
	Skipped   *xmlDetail `xml:"skipped"`
}

type xmlDetail struct {
	Message string `xml:"message,attr"`
	Body    string `xml:",chardata"`
}

type xmlSuite struct {
	Name     string     `xml:"name,attr"`
	Tests    int        `xml:"tests,attr"`
	Failures int        `xml:"failures,attr"`
	Errors   int        `xml:"errors,attr"`
	Skipped  int        `xml:"skipped,attr"`
	Time     float64    `xml:"time,attr"`
	Cases    []xmlCase  `xml:"testcase"`
	Inner    []xmlSuite `xml:"testsuite"`
}

func parseFile(path string, rep *Report) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var top struct {
		Suites []xmlSuite `xml:"testsuite"`
		// 有的工具直接以 <testsuite> 为根。
		Root *xmlSuite `xml:"-"`
	}
	if err := xml.Unmarshal(raw, &top); err != nil {
		return err
	}
	var suites []xmlSuite
	if len(top.Suites) == 0 {
		var single xmlSuite
		if err := xml.Unmarshal(raw, &single); err != nil {
			return err
		}
		if single.Name == "" {
			return fmt.Errorf("%s 不是 JUnit 报告", path)
		}
		suites = []xmlSuite{single}
	} else {
		suites = top.Suites
	}
	for _, s := range suites {
		addSuite(path, s, rep)
	}
	return nil
}

func addSuite(path string, s xmlSuite, rep *Report) {
	rel, _ := filepath.Rel(rep.Dir, path)
	rel = filepath.ToSlash(rel)
	name := s.Name
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(path), ".xml")
	}
	rep.Suites = append(rep.Suites, Suite{
		Name: name, File: rel, Tests: s.Tests, Failures: s.Failures,
		Errors: s.Errors, Skipped: s.Skipped, Time: s.Time,
	})
	rep.Tests += s.Tests
	rep.Failures += s.Failures
	rep.Errors += s.Errors
	rep.Skipped += s.Skipped
	rep.Time += s.Time
	for _, c := range s.Cases {
		status, msg := "passed", ""
		switch {
		case c.Failure != nil:
			status, msg = "failed", detailText(c.Failure)
		case c.Error != nil:
			status, msg = "error", detailText(c.Error)
		case c.Skipped != nil:
			status = "skipped"
		}
		rep.Cases = append(rep.Cases, Case{
			Suite: name, Name: c.Name, Class: c.Classname, Time: c.Time, Status: status, Message: msg,
		})
	}
	for _, inner := range s.Inner {
		addSuite(path, inner, rep)
	}
}

func detailText(d *xmlDetail) string {
	msg := strings.TrimSpace(d.Message)
	body := strings.TrimSpace(d.Body)
	if msg == "" {
		msg = body
	}
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	return msg
}
