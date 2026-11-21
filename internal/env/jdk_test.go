package env

import (
	"os"
	"strings"
	"testing"
)

// TestParseJavaVersion 覆盖 `java -version` 输出的两种历史格式：
// 新版 "21.0.7"、老版 "1.8.0_401"（主版本在第二段）。解析错了会选错 JDK，
// 项目可能用 8 的语法跑在 17 上（或反之），报错还看不出是版本选错了。
func TestParseJavaVersion(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want int
	}{
		{"新版 temurin", "openjdk version \"21.0.7\" 2024-04-16 LTS\nOpenJDK Runtime Environment Temurin-21.0.7+9", 21},
		{"新版 oracle", "java version \"17.0.2\" 2022-01-18\nJava(TM) SE Runtime Environment", 17},
		{"老版 1.8", "java version \"1.8.0_401\"\nJava(TM) SE Runtime Environment (build 1.8.0_401-b10)", 8},
		{"只有主版本号", "openjdk version \"21\"", 21},
		{"只有一行", "java version \"11.0.19\" 2023-04-18", 11},
		{"多行且 version 不在首行", "Picked up JAVA_TOOL_OPTIONS: -Xmx1g\nopenjdk version \"17.0.9\" 2023-10-17", 17},
		{"空输入", "", 0},
		{"没有 version 字样", "some random output\nanother line", 0},
		{"引号不闭合", "openjdk version \"21.0.7", 0},
		{"非数字版本", "openjdk version \"ea-snapshot\"", 0},
	}
	for _, c := range cases {
		if got := parseJavaVersion(c.in); got != c.want {
			t.Errorf("%s: parseJavaVersion = %d, want %d", c.name, got, c.want)
		}
	}
}

// TestJDKVersionFromHome 目录名推断版本：路径里带版本号的（temurin-21.0.7+9.jdk、
// jdk-17）优先，不带的可执行文件的目录才回退去跑 java -version。
// 这里全用不存在的路径，所以只走"目录名推断"分支——正是扫描器实际依赖的那条。
func TestJDKVersionFromHome(t *testing.T) {
	cases := []struct {
		home string
		want int
	}{
		{`C:\Program Files\Java\temurin-21.0.7+9.jdk`, 21},
		{`C:\Program Files\Eclipse Adoptium\jdk-17.0.2.1+1`, 17},
		{`C:\Users\u\.jdks\corretto-11.0.19`, 11},
		{`/usr/lib/jvm/java-17-openjdk-amd64`, 17},
		{`C:\jdks\jdk-8`, 8},
		{`C:\jdks\zulu11.62.17-ca-jdk11.0.19`, 0}, // 版本号紧跟字母，LastIndexAny("-") 取错段
		{`C:\jdks\junk`, 0},
		{`C:\no\such\dir`, 0},
	}
	for _, c := range cases {
		if got := jdkVersionFromHome(c.home); got != c.want {
			t.Errorf("jdkVersionFromHome(%q) = %d, want %d", c.home, got, c.want)
		}
	}
}

// TestSortJDKs 版本降序、同版本按 home 字典序——GUI 的 JDK 列表与 ResolveJDK
// 的"第一个可用"都依赖这个稳定顺序，顺序乱了用户每次看到的默认 JDK 都可能变。
func TestSortJDKs(t *testing.T) {
	jdks := []JDK{
		{Version: 11, Home: "C:/b/jdk-11"},
		{Version: 21, Home: "C:/z/jdk-21"},
		{Version: 17, Home: "C:/a/jdk-17"},
		{Version: 21, Home: "C:/a/jdk-21"}, // 同版本，home 更小
	}
	sortJDKs(jdks)
	want := []JDK{
		{Version: 21, Home: "C:/a/jdk-21"},
		{Version: 21, Home: "C:/z/jdk-21"},
		{Version: 17, Home: "C:/a/jdk-17"},
		{Version: 11, Home: "C:/b/jdk-11"},
	}
	for i := range want {
		if jdks[i].Version != want[i].Version || jdks[i].Home != want[i].Home {
			t.Fatalf("第 %d 项 = %+v, want %+v\n全部: %+v", i, jdks[i], want[i], jdks)
		}
	}
}

// TestSortJDKsEmpty 空列表不能 panic（扫描不到任何 JDK 时调用方会走到这里）。
func TestSortJDKsEmpty(t *testing.T) {
	sortJDKs(nil)
	sortJDKs([]JDK{})
}

// TestHasJavaBin 检查的是 bin/java(.exe)，不是任意文件——把 JRE 的 README
// 当成 java 会让扫描器报出一个假 JDK，启动时才发现没有 java 可执行。
func TestHasJavaBin(t *testing.T) {
	dir := t.TempDir()
	if hasJavaBin(dir) {
		t.Fatal("空目录不该被认成 JDK")
	}
	binDir := dir + "/bin"
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binDir+"/README.txt", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if hasJavaBin(dir) {
		t.Fatal("只有 README 不算 JDK")
	}
	if err := os.WriteFile(binDir+"/java.exe", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !hasJavaBin(dir) {
		t.Fatal("有 bin/java.exe 应算 JDK")
	}
}

// TestScanDir 扫描逻辑的三条规则：
//   - 有 bin/java 的目录算 JDK，版本从目录名推；
//   - 隐藏目录（.开头）跳过——否则 .cache 之类会被当成候选；
//   - 名字带空格的默认跳过，除非含已知厂商名（"Eclipse Adoptium" 这类官方布局）。
//
// 厂商目录（如 Eclipse Adoptium/jdk-17...）由 jdkWindows 单独加进 roots，
// 不在通用递归里——所以对厂商目录单独调一次 scanDir，与真实用法一致。
func TestScanDir(t *testing.T) {
	root := t.TempDir()
	mkdir := func(parts ...string) string {
		p := root
		for _, part := range parts {
			p = p + "/" + part
		}
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mkJava := func(parts ...string) string {
		p := mkdir(append(parts, "bin")...)
		if err := os.WriteFile(p+"/java.exe", []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	mkJava("jdk-17")               // 认：版本 17
	mkJava("temurin-21.0.7+9.jdk") // 认：版本 21
	mkJava(".hidden-jdk-11")       // 跳过：隐藏目录
	mkJava("some random dir")      // 跳过：带空格且不含厂商名
	mkJava("Amazon Corretto")      // 认：带空格但含厂商名，推不出版本 → 0
	mkJava("junk")                 // 认：没有版本号，ver=0
	mkdir("jdk-11")                // 无 bin/java，递归进去（空）
	// 厂商目录（jdkWindows 把它单独加进 roots）下的子 JDK：
	// scanDir 的 root 是"装着 JDK 的目录"，不是 JDK 本身。
	vendor := mkdir("Eclipse Adoptium")
	nestedHome := mkdir("Eclipse Adoptium", "jdk-17.0.2.1+1")
	if err := os.MkdirAll(nestedHome+"/bin", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nestedHome+"/bin/java.exe", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	assertVersion := func(label string, jdks []JDK, want int) {
		t.Helper()
		for _, j := range jdks {
			if strings.HasSuffix(j.Home, label) {
				if j.Version != want {
					t.Errorf("%s 版本 = %d, want %d", label, j.Version, want)
				}
				return
			}
		}
		t.Errorf("%s 没被扫到: %+v", label, jdks)
	}

	top := scanDir(root, 3)
	if len(top) != 4 {
		t.Fatalf("顶层应扫到 4 个 JDK, got %d: %+v", len(top), top)
	}
	assertVersion("jdk-17", top, 17)
	assertVersion("temurin-21.0.7+9.jdk", top, 21)
	assertVersion("Amazon Corretto", top, 0)
	assertVersion("junk", top, 0)

	// 厂商目录作为 root（jdkWindows 的用法）
	nested := scanDir(vendor, 3)
	if len(nested) != 1 {
		t.Fatalf("厂商目录下应扫到 1 个, got %d: %+v", len(nested), nested)
	}
	assertVersion("jdk-17.0.2.1+1", nested, 17)
}
