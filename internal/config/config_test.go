package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestDefaultHomeEnvOverride RUNLITE_HOME 是打包验收与多主目录并存的开关，
// 必须优先于用户主目录——否则测试与本机 daemon 会互相踩。
func TestDefaultHomeEnvOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RUNLITE_HOME", dir)
	if got := DefaultHome(); got != dir {
		t.Fatalf("DefaultHome = %q, want %q", got, dir)
	}
}

// TestDefaultHomeFallsBackToDotRunlite 没有环境变量时回落到 <home>/.runlite。
func TestDefaultHomeFallsBackToDotRunlite(t *testing.T) {
	t.Setenv("RUNLITE_HOME", "")
	got := DefaultHome()
	if got == "" {
		t.Fatal("DefaultHome 不该返回空")
	}
	if filepath.Base(got) != ".runlite" {
		t.Fatalf("DefaultHome = %q, 期望以 .runlite 结尾", got)
	}
}

// TestFor 所有派生路径都必须落在 home 下：effects 目录是效果日志与备份的根，
// 拼错了会把备份写到别处，撤回时找不到载荷。
func TestFor(t *testing.T) {
	p := For(`C:\runlite-home`)
	cases := map[string]string{
		"Home":     `C:\runlite-home`,
		"Projects": `C:\runlite-home\projects.json`,
		"Runs":     `C:\runlite-home\runs`,
		"Settings": `C:\runlite-home\settings.json`,
		"Daemon":   `C:\runlite-home\daemon.json`,
		"Effects":  `C:\runlite-home\effects`,
	}
	got := map[string]string{
		"Home": p.Home, "Projects": p.Projects, "Runs": p.Runs,
		"Settings": p.Settings, "Daemon": p.Daemon, "Effects": p.Effects,
	}
	for name, want := range cases {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
}

// TestLoadSettings 覆盖读配置的每条分支：文件不存在、空文件都回落默认值
// （首次运行不该报错），坏 JSON 必须报错（不能静默用默认值盖掉用户配置）。
func TestLoadSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")

	// 不存在 → 默认值
	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("不存在的配置不该报错: %v", err)
	}
	if s.RingSize != 2000 {
		t.Fatalf("默认 RingSize = %d, want 2000", s.RingSize)
	}

	// 空文件 → 默认值（daemon 起不来时可能留下 0 字节文件）
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("写空文件: %v", err)
	}
	s, err = LoadSettings(path)
	if err != nil || s.RingSize != 2000 {
		t.Fatalf("空文件应回落默认值, got %+v, %v", s, err)
	}

	// 合法配置
	raw := `{"toolPaths":{"java":"C:/jdk/bin/java.exe"},"ringSize":500,"startTimeout":"90s"}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("写配置: %v", err)
	}
	s, err = LoadSettings(path)
	if err != nil {
		t.Fatalf("读配置: %v", err)
	}
	if s.RingSize != 500 || s.StartTimeout != "90s" || s.JdkPaths["java"] != "C:/jdk/bin/java.exe" {
		t.Fatalf("配置内容不对: %+v", s)
	}

	// 坏 JSON → 报错（不能静默用默认值，否则用户的 toolPaths 会被无声丢掉）
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("写坏配置: %v", err)
	}
	if _, err = LoadSettings(path); err == nil {
		t.Fatal("坏 JSON 应报错")
	}

	// ringSize 非正数 → 回落默认（防止手改配置把日志环设成 0 导致永远不记录）
	if err := os.WriteFile(path, []byte(`{"ringSize":0}`), 0o600); err != nil {
		t.Fatalf("写配置: %v", err)
	}
	s, err = LoadSettings(path)
	if err != nil || s.RingSize != 2000 {
		t.Fatalf("ringSize<=0 应回落 2000, got %d, %v", s.RingSize, err)
	}
}

// TestSaveSettingsRoundTrip 写出去要能原样读回来，且字段名与 daemon/GUI 约定一致
// （toolPaths 而不是 jdkPaths——拼错会让 GUI 的设置静默失效）。
func TestSaveSettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "settings.json") // 目录不存在也要能建

	in := &Settings{
		JdkPaths:     map[string]string{"java": "C:/jdk/bin/java.exe"},
		StartTimeout: "90s",
		StopGrace:    "10s",
		RingSize:     750,
	}
	if err := SaveSettings(path, in); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	out, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if out.RingSize != 750 || out.StartTimeout != "90s" || out.StopGrace != "10s" {
		t.Fatalf("往返不一致: %+v", out)
	}
	if out.JdkPaths["java"] != "C:/jdk/bin/java.exe" {
		t.Fatalf("toolPaths 往返不一致: %+v", out.JdkPaths)
	}

	// 字段名核对：toolPaths 是 daemon 与 GUI 之间的约定
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读回文件: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("解析: %v", err)
	}
	if _, ok := m["toolPaths"]; !ok {
		t.Fatalf("JSON 里应写 toolPaths: %s", raw)
	}
}

// TestSaveSettingsNilAndDefault nil 配置要明确报错（写出一个 "null" 文件会让
// 下次读取变成"没有配置"，比报错更难查）；RingSize<=0 要补默认值。
func TestSaveSettingsNilAndDefault(t *testing.T) {
	if err := SaveSettings(filepath.Join(t.TempDir(), "s.json"), nil); err == nil {
		t.Fatal("nil 配置应报错")
	}
	path := filepath.Join(t.TempDir(), "s.json")
	if err := SaveSettings(path, &Settings{RingSize: -1}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	out, err := LoadSettings(path)
	if err != nil || out.RingSize != 2000 {
		t.Fatalf("RingSize<=0 应补 2000, got %d, %v", out.RingSize, err)
	}
}

// TestSaveSettingsAtomic 原子写：不能留下 .tmp 残留，也不能写出半份文件。
func TestSaveSettingsAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := SaveSettings(path, &Settings{RingSize: 100}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	// 连续写两次：第二次的 rename 要覆盖第一次，且不留 .tmp
	if err := SaveSettings(path, &Settings{RingSize: 200}); err != nil {
		t.Fatalf("第二次 SaveSettings: %v", err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("原子写留下了 .tmp 残留, err=%v", err)
	}
	out, err := LoadSettings(path)
	if err != nil || out.RingSize != 200 {
		t.Fatalf("第二次写入应生效, got %d, %v", out.RingSize, err)
	}
}

// TestDaemonInfoRoundTrip daemon.json 是客户端找 daemon 的唯一凭据：
// 写出去要能读回来，缺端口/令牌的记录必须判为无效（否则客户端会拿着废凭据
// 去连一个不存在的端口，报"连接失败"而不是"配置坏了"）。
func TestDaemonInfoRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.json")

	in := &DaemonInfo{PID: 4321, Port: 63001, Token: "tok-abc", Exe: `C:\runlite\runlite.exe`, Started: "2026-11-10T00:00:00Z", Created: 12345}
	if err := WriteDaemonInfo(path, in); err != nil {
		t.Fatalf("WriteDaemonInfo: %v", err)
	}
	out, err := ReadDaemonInfo(path)
	if err != nil {
		t.Fatalf("ReadDaemonInfo: %v", err)
	}
	if out.PID != 4321 || out.Port != 63001 || out.Token != "tok-abc" || out.Exe != in.Exe || out.Created != 12345 {
		t.Fatalf("往返不一致: %+v", out)
	}

	// 缺端口 → 无效
	if err := WriteDaemonInfo(path, &DaemonInfo{Token: "t"}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := ReadDaemonInfo(path); err == nil {
		t.Fatal("缺端口应判为无效")
	}
	// 缺令牌 → 无效
	if err := WriteDaemonInfo(path, &DaemonInfo{Port: 63001}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := ReadDaemonInfo(path); err == nil {
		t.Fatal("缺令牌应判为无效")
	}
	// 坏 JSON → 报错
	if err := os.WriteFile(path, []byte("{bad"), 0o600); err != nil {
		t.Fatalf("write bad: %v", err)
	}
	if _, err := ReadDaemonInfo(path); err == nil {
		t.Fatal("坏 JSON 应报错")
	}
	// 不存在 → 报错（调用方据此提示"daemon 没在跑"）
	if _, err := ReadDaemonInfo(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("不存在的 daemon.json 应报错")
	}
}
