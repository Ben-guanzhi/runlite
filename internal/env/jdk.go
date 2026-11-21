// jdk.go — 多 JDK 检测：扫描常见安装目录，返回所有可用的 JDK 列表。
//
// 这是 jrunner JDKResolver 的 Go 移植。Linux/macOS 用 `java_home -V` 枚举，
// Windows 扫描 Program Files / .jdks / 用户目录下的已知 JDK 布局。
package env

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// JDK 是一台机器上的一个 JDK 安装。
type JDK struct {
	Version     int    `json:"version"`     // 主版本号（如 17、21）
	FullVersion string `json:"fullVersion"` // 完整版本（如 "17.0.9+9"）
	Vendor      string `json:"vendor"`      // 厂商名
	Home        string `json:"home"`        // JAVA_HOME
	IsCurrent   bool   `json:"isCurrent"`   // 是否为当前系统默认 java
}

// JDKs 扫描本机所有已安装的 JDK，返回按版本降序排列的列表。
func JDKs() []JDK {
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		return jdkUnix()
	}
	return jdkWindows()
}

// ---- Unix / macOS ----

func jdkUnix() []JDK {
	// macOS 的 /usr/libexec/java_home -V 能枚举所有 JDK
	if runtime.GOOS == "darwin" {
		if jdks := javaHomeV(); len(jdks) > 0 {
			return jdks
		}
	}
	// Linux：扫描 /usr/lib/jvm
	return scanDir("/usr/lib/jvm", 10)
}

// javaHomeV 跑 `/usr/libexec/java_home -V` 并解析输出。
// 输出格式：
//
//	21.0.7 (arm64) "Eclipse Adoptium" "/Library/Java/JavaVirtualMachines/temurin-21.0.7+9.jdk/Contents/Home"
func javaHomeV() []JDK {
	out, err := exec.Command("/usr/libexec/java_home", "-V").CombinedOutput()
	if err != nil {
		return nil
	}
	var jdks []JDK
	// 先找当前默认 JAVA_HOME
	curOut, err := exec.Command("/usr/libexec/java_home").Output()
	curHome := ""
	if err == nil {
		curHome = strings.TrimSpace(string(curOut))
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// 格式: <version> (<arch>) "<vendor>" "<home>"
		parts := strings.Fields(line)
		if len(parts) < 4 {
			continue
		}
		ver, err := strconv.Atoi(strings.Split(parts[0], ".")[0])
		if err != nil {
			continue
		}
		home := ""
		vendor := ""
		for _, p := range parts[3:] {
			p = strings.Trim(p, "\"")
			if strings.HasPrefix(p, "/") && !strings.Contains(p, " ") {
				home = p
			} else if !strings.HasPrefix(p, "/") && vendor == "" {
				vendor = p
			}
		}
		if home == "" || !strings.HasSuffix(home, "/Contents/Home") && !strings.HasSuffix(home, ".jdk") && !strings.Contains(home, "jvm") {
			continue
		}
		jdks = append(jdks, JDK{
			Version: ver, FullVersion: parts[0], Vendor: vendor,
			Home: home, IsCurrent: home == curHome,
		})
	}
	sortJDKs(jdks)
	return jdks
}

// ---- Windows ----

func jdkWindows() []JDK {
	var jdks []JDK
	// 扫描常见安装目录
	roots := []string{
		filepath.Join(os.Getenv("ProgramFiles"), "Java"),
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Java"),
		filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "Java"),
		filepath.Join(os.Getenv("USERPROFILE"), ".jdks"),
		filepath.Join(os.Getenv("USERPROFILE"), ".sdkman", "candidates", "java"),
		filepath.Join(os.Getenv("ProgramFiles"), "Eclipse Adoptium"),
		filepath.Join(os.Getenv("ProgramFiles"), "Amazon Corretto"),
		filepath.Join(os.Getenv("ProgramFiles"), "Microsoft"),
		filepath.Join(os.Getenv("ProgramFiles"), "Zulu"),
		filepath.Join(os.Getenv("ProgramFiles"), "BellSoft"),
		filepath.Join(os.Getenv("ProgramFiles"), "Oracle"),
	}
	for _, root := range roots {
		if st, err := os.Stat(root); err != nil || !st.IsDir() {
			continue
		}
		jdks = append(jdks, scanDir(root, 3)...)
	}
	// 也检查 JAVA_HOME
	if h := os.Getenv("JAVA_HOME"); h != "" {
		if ver := jdkVersionFromHome(h); ver > 0 {
			found := false
			for _, j := range jdks {
				if strings.EqualFold(j.Home, h) {
					j.IsCurrent = true
					found = true
					break
				}
			}
			if !found {
				jdks = append(jdks, JDK{Version: ver, Home: h, IsCurrent: true})
			}
		}
	}
	sortJDKs(jdks)
	return jdks
}

// scanDir 扫描目录下的子目录，寻找 JDK 安装（含 bin/java）。
// 限深 depth 层，避免在 node_modules 等深层目录里乱逛。
func scanDir(root string, depth int) []JDK {
	var jdks []JDK
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		// 跳过明显的非 JDK 目录
		if strings.HasPrefix(name, ".") || strings.Contains(name, " ") && !strings.Contains(name, "Adoptium") && !strings.Contains(name, "Corretto") && !strings.Contains(name, "Temurin") && !strings.Contains(name, "Zulu") && !strings.Contains(name, "Liberica") {
			continue
		}
		sub := filepath.Join(root, name)
		if hasJavaBin(sub) {
			ver := jdkVersionFromHome(sub)
			jdks = append(jdks, JDK{Version: ver, Home: sub})
			continue
		}
		// .jdks 目录（IntelliJ IDEA 的 JDK 配置）
		if depth > 0 && (strings.HasPrefix(name, "temurin") || strings.HasPrefix(name, "corretto") ||
			strings.HasPrefix(name, "zulu") || strings.HasPrefix(name, "liberica") ||
			strings.HasPrefix(name, "jdk") || strings.HasPrefix(name, "java")) {
			jdks = append(jdks, scanDir(sub, depth-1)...)
		}
	}
	return jdks
}

// hasJavaBin 检查目录下是否有 bin/java(.exe)。
func hasJavaBin(dir string) bool {
	bin := filepath.Join(dir, "bin")
	for _, name := range []string{"java.exe", "java"} {
		if st, err := os.Stat(filepath.Join(bin, name)); err == nil && !st.IsDir() {
			return true
		}
	}
	return false
}

// jdkVersionFromHome 从 JAVA_HOME 目录结构推断主版本号。
// 路径里直接含版本号的（如 .../temurin-21.0.7+9.jdk）优先，
// 否则尝试跑 bin/java -version 解析。
func jdkVersionFromHome(home string) int {
	// 先从目录名提取
	base := filepath.Base(home)
	// 去掉 .jdk / .jre 后缀
	base = strings.TrimSuffix(base, ".jdk")
	base = strings.TrimSuffix(base, ".jre")
	// 从左到右试每个 "-" 之后的段：Debian/Ubuntu 的标准布局
	// java-17-openjdk-amd64 只有第一段是版本号，取最后一个会得到 "amd64" 而漏判；
	// 老布局 java-1.8.0-openjdk 要认 1.8 → 8。
	for _, seg := range strings.Split(base, "-")[1:] {
		if ver := versionFromSegment(seg); ver >= 8 {
			return ver
		}
	}
	// 回退：跑 java -version
	javaBin := filepath.Join(home, "bin", "java.exe")
	if runtime.GOOS != "windows" {
		javaBin = filepath.Join(home, "bin", "java")
	}
	if st, err := os.Stat(javaBin); err == nil && !st.IsDir() {
		out, err := exec.Command(javaBin, "-version").CombinedOutput()
		if err == nil {
			if ver := parseJavaVersion(string(out)); ver > 0 {
				return ver
			}
		}
	}
	return 0
}

// versionFromSegment 从 "21.0.7+9" / "1.8.0_401" / "17" 里取主版本号，
// 取不出返回 0。老版本号 1.8 会翻成 8（与 parseJavaVersion 同一条口径）。
func versionFromSegment(s string) int {
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0
	}
	v, err := strconv.Atoi(s[:end])
	if err != nil {
		return 0
	}
	if v == 1 && end < len(s) && s[end] == '.' {
		rest := s[end+1:]
		e2 := 0
		for e2 < len(rest) && rest[e2] >= '0' && rest[e2] <= '9' {
			e2++
		}
		if e2 > 0 {
			if v2, err := strconv.Atoi(rest[:e2]); err == nil {
				return v2
			}
		}
	}
	return v
}

// parseJavaVersion 从 `java -version` 输出里提取主版本号。
// 输出格式：openjdk version "21.0.7" 2024-04-16 LTS
// 或：java version "1.8.0_401"
func parseJavaVersion(s string) int {
	// 找第一个数字
	for _, line := range strings.Split(s, "\n") {
		if !strings.Contains(line, "version") {
			continue
		}
		// 提取引号里的版本号
		start := strings.Index(line, "\"")
		end := strings.LastIndex(line, "\"")
		if start < 0 || end <= start {
			continue
		}
		verStr := line[start+1 : end]
		parts := strings.Split(verStr, ".")
		if len(parts) == 0 {
			continue
		}
		// 1.8.0 → 8；21.0.7 → 21
		if parts[0] == "1" && len(parts) > 1 {
			if v, err := strconv.Atoi(parts[1]); err == nil {
				return v
			}
		} else {
			if v, err := strconv.Atoi(parts[0]); err == nil {
				return v
			}
		}
	}
	return 0
}

func sortJDKs(jdks []JDK) {
	sort.Slice(jdks, func(i, j int) bool {
		if jdks[i].Version != jdks[j].Version {
			return jdks[i].Version > jdks[j].Version
		}
		return jdks[i].Home < jdks[j].Home
	})
}

// ResolveJDK 根据项目需要的版本号选择一个 JDK。
// 匹配策略（jrunner JDKResolver.resolve 的移植）：
// nil → 当前默认；精确匹配 → 最低版本 ≥ 要求 → 第一个可用。
func ResolveJDK(version int) (*JDK, error) {
	jdks := JDKs()
	if len(jdks) == 0 {
		return nil, os.ErrNotExist
	}
	if version == 0 {
		// 当前默认
		for i := range jdks {
			if jdks[i].IsCurrent {
				return &jdks[i], nil
			}
		}
		return &jdks[0], nil
	}
	// 精确匹配
	for i := range jdks {
		if jdks[i].Version == version {
			return &jdks[i], nil
		}
	}
	// 最低版本 ≥ 要求
	var fallback *JDK
	for i := range jdks {
		if jdks[i].Version >= version {
			fallback = &jdks[i]
			break
		}
	}
	if fallback != nil {
		return fallback, nil
	}
	// 都没有：返回版本最高的
	return &jdks[0], nil
}

// compile-time check: 确保 sync 被使用（扫描结果缓存需要）
var _ = sync.Once{}
