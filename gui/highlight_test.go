package main

import "testing"

func rangesOf(rs []hlRange, row int, kind hlKind) []hlRange {
	var out []hlRange
	for _, r := range rs {
		if r.Row == row && r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

func TestHighlightJavaKeywordsCommentsAndStrings(t *testing.T) {
	text := "public class A {\n  // don't color me\n  String s = \"hello\";\n}"
	rs := highlightRanges(text, "java")

	kw := rangesOf(rs, 0, hlKeyword)
	if len(kw) < 2 {
		t.Fatalf("第 0 行该有 public/class 两个关键字，实得 %+v", rs)
	}
	if kw[0].Start != 0 || kw[0].End != 6 {
		t.Fatalf("第一个关键字应是 public（0..6），实得 %+v", kw[0])
	}
	cm := rangesOf(rs, 1, hlComment)
	if len(cm) != 1 || cm[0].Start != 2 || cm[0].End != len("  // don't color me") {
		t.Fatalf("注释应从 // 起到行尾，实得 %+v", cm)
	}
	// 注释里的 'don't' 不能被当成字符串：字符串只该出现在第 2 行的 "hello"。
	if got := rangesOf(rs, 1, hlString); len(got) != 0 {
		t.Fatalf("注释里的引号被标成字符串：%+v", got)
	}
	str := rangesOf(rs, 2, hlString)
	if len(str) != 1 || str[0].Start != 13 || str[0].End != 20 {
		t.Fatalf("字符串范围不对，实得 %+v（行=%q）", str, "  String s = \"hello\";")
	}
}

func TestHighlightYamlKeysAndNumbers(t *testing.T) {
	text := "server:\n  port: 8080\nspring:\n  profiles:\n    active: dev"
	rs := highlightRanges(text, "yaml")

	key := rangesOf(rs, 0, hlKey)
	if len(key) != 1 || key[0].Start != 0 || key[0].End != len("server") {
		t.Fatalf("server: 的键范围不对，实得 %+v", key)
	}
	portKey := rangesOf(rs, 1, hlKey)
	if len(portKey) != 1 || portKey[0].Start != 2 || portKey[0].End != len("  port") {
		t.Fatalf("port: 的键范围不对（应含缩进前的两格），实得 %+v", portKey)
	}
	num := rangesOf(rs, 1, hlNumber)
	if len(num) != 1 || num[0].Start != 8 || num[0].End != 12 {
		t.Fatalf("8080 的数字范围不对，实得 %+v", num)
	}
}

func TestHighlightXmlTagAndAttribute(t *testing.T) {
	text := `<bean id="demo" class="A"/>`
	rs := highlightRanges(text, "xml")

	tags := rangesOf(rs, 0, hlTag)
	if len(tags) != 1 || tags[0].Start != 0 || tags[0].End != len("<bean") {
		t.Fatalf("起始标签范围不对，实得 %+v", tags)
	}
	attrs := rangesOf(rs, 0, hlKeyword)
	if len(attrs) != 2 {
		t.Fatalf("该标出 id 与 class 两个属性名，实得 %+v", attrs)
	}
	// 属性名不包含等号（Go 正则没有 lookahead，尾巴由 trimAttrEqual 裁掉）。
	if attrs[0].Start != 6 || attrs[0].End != 8 {
		t.Fatalf("属性 id 的范围应是 6..8（等号之前），实得 %+v", attrs[0])
	}
	if got := rangesOf(rs, 0, hlString); len(got) != 2 {
		t.Fatalf("两个属性值都该按字符串着色，实得 %+v", got)
	}
}

func TestHighlightPropertiesKey(t *testing.T) {
	text := "server.port=8080\n# comment line\nspring.datasource.url: jdbc:x"
	rs := highlightRanges(text, "properties")

	key := rangesOf(rs, 0, hlKey)
	if len(key) != 1 || key[0].Start != 0 || key[0].End != len("server.port") {
		t.Fatalf("properties 键范围不对，实得 %+v", key)
	}
	if got := rangesOf(rs, 1, hlComment); len(got) != 1 {
		t.Fatalf("注释行没被标成注释，实得 %+v", got)
	}
	if got := rangesOf(rs, 2, hlKey); len(got) != 1 {
		t.Fatalf("冒号分隔的 properties 键没被识别，实得 %+v", got)
	}
}

func TestLanguageForExtensions(t *testing.T) {
	cases := map[string]string{
		"src/application.yml":  "yaml",
		"application-dev.yaml": "yaml",
		"pom.xml":              "xml",
		"src/main/java/A.java": "java",
		"build.gradle.kts":     "kotlin",
		"app.properties":       "properties",
		"README.md":            "markdown",
		"data.sql":             "sql",
		"run.sh":               "shell",
		"package.json":         "json",
		"deploy/nginx.conf":    "properties",
		"unknown.bin":          "text",
	}
	for path, want := range cases {
		if got := languageFor(path); got != want {
			t.Errorf("languageFor(%q) = %q，想要 %q", path, got, want)
		}
	}
}
