package testrun

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

const surefire = `<?xml version="1.0" encoding="UTF-8"?>
<testsuite name="com.demo.UserServiceTest" tests="3" failures="1" errors="0" skipped="1" time="0.42">
  <testcase name="findById" classname="com.demo.UserServiceTest" time="0.1"/>
  <testcase name="save" classname="com.demo.UserServiceTest" time="0.2">
    <failure message="expected: 1 but was: 2">stack...</failure>
  </testcase>
  <testcase name="slow" classname="com.demo.UserServiceTest" time="0">
    <skipped message="disabled"/>
  </testcase>
</testsuite>`

const gradleNested = `<?xml version="1.0" encoding="UTF-8"?>
<testsuites>
  <testsuite name="com.demo.ApiTest" tests="2" failures="0" errors="1" skipped="0" time="1.5">
    <testcase name="ok" classname="com.demo.ApiTest" time="0.5"/>
    <testcase name="boom" classname="com.demo.ApiTest" time="1.0">
      <error message="java.lang.IllegalStateException: bad&#10;at X.y(X.java:3)"/>
    </testcase>
  </testsuite>
</testsuites>`

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestParseSurefire(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "target", "surefire-reports", "TEST-com.demo.UserServiceTest.xml"), surefire)
	rep, err := Parse(dir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Tests != 3 || rep.Failures != 1 || rep.Skipped != 1 || rep.Errors != 0 {
		t.Fatalf("计数错了: %+v", rep)
	}
	if rep.Passed {
		t.Error("有失败时 Passed 不该为 true")
	}
	if len(rep.Cases) != 3 {
		t.Fatalf("用例数 = %d, 期望 3", len(rep.Cases))
	}
	byName := map[string]Case{}
	for _, c := range rep.Cases {
		byName[c.Name] = c
	}
	if byName["save"].Status != "failed" || byName["save"].Message != "expected: 1 but was: 2" {
		t.Errorf("失败用例 = %+v", byName["save"])
	}
	if byName["slow"].Status != "skipped" {
		t.Errorf("跳过用例 = %+v", byName["slow"])
	}
	if byName["findById"].Status != "passed" {
		t.Errorf("通过用例 = %+v", byName["findById"])
	}
	if rep.Suites[0].File != "target/surefire-reports/TEST-com.demo.UserServiceTest.xml" {
		t.Errorf("报告路径应相对工程: %q", rep.Suites[0].File)
	}
}

func TestParseGradleNestedAndErrors(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "build", "test-results", "test", "TEST-com.demo.ApiTest.xml"), gradleNested)
	rep, err := Parse(dir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Tests != 2 || rep.Errors != 1 || rep.Passed {
		t.Fatalf("计数错了: %+v", rep)
	}
	for _, c := range rep.Cases {
		if c.Name == "boom" {
			if c.Status != "error" {
				t.Errorf("错误用例状态 = %q", c.Status)
			}
			if c.Message != "java.lang.IllegalStateException: bad" {
				t.Errorf("错误信息只取第一行: %q", c.Message)
			}
		}
	}
}

// TestParseSinceFiltersOldReports 保证“这次是绿的”不会读到上一轮的旧报告。
func TestParseSinceFiltersOldReports(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "target", "surefire-reports", "TEST-Old.xml")
	write(t, old, surefire)
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	rep, err := Parse(dir, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Tests != 0 || rep.Passed {
		t.Fatalf("旧报告被算进来了: %+v", rep)
	}
}

// TestParseNoReports 返回空报告而不是错误：没跑过测试和“报告坏了”是两回事。
func TestParseNoReports(t *testing.T) {
	rep, err := Parse(t.TempDir(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Tests != 0 || rep.Passed {
		t.Fatalf("空目录结果 = %+v", rep)
	}
}

// TestParseSkipsGitDir 确认不会把仓库里别处的报告（比如构建产物目录之外）算进来。
func TestParseSkipsGitDir(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".git", "target", "surefire-reports", "TEST-X.xml"), surefire)
	rep, err := Parse(dir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Tests != 0 {
		t.Fatalf(".git 下的报告被算进来了: %+v", rep)
	}
}
