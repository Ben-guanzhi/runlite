package main

// 文件预览的语法高亮。
//
// Fyne 没有 NSTextView 那种"临时属性"，所以这里的选择是：纯函数算出每个 token 的
// 行列范围（可在单测里断言），再把这些范围打到 widget.TextGrid 上——TextGrid 的
// SetStyleRange 正好是按行列配色的，编辑仍然交给 Entry（高亮和编辑分开，和
// jrunner 用临时属性不污染文本的动机一致：查看时可以着色，改的时候不被颜色挡住）。
//
// 只做"够用"的扫描：注释 / 字符串 / 注解 / 标签 / 键 / 关键字 / 数字 / 标题。
// 这不是编译器，错标一个 token 的代价只是颜色不对，不值得引入完整词法分析器。

import (
	"image/color"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type hlKind int

const (
	hlComment hlKind = iota
	hlString
	hlKeyword
	hlNumber
	hlAnnotation
	hlKey
	hlTag
	hlHeading
)

// hlRange 是某一行 [Start, End) 列的 token 范围。End 是开区间，落到 TextGrid
// 的时候要减一（SetStyleRange 的 endCol 是含的）。
type hlRange struct {
	Row   int
	Start int
	End   int
	Kind  hlKind
}

// 语言按扩展名判定；不认识的语言只做"注释/字符串"这类通用扫描。
func languageFor(path string) string {
	base := strings.ToLower(filepath.Base(path))
	ext := strings.ToLower(filepath.Ext(base))
	switch base {
	case "pom.xml":
		return "xml"
	}
	switch ext {
	case ".yaml", ".yml":
		return "yaml"
	case ".properties", ".ini", ".conf", ".cfg", ".env":
		return "properties"
	case ".xml", ".html", ".htm", ".xsd", ".tpl":
		return "xml"
	case ".json", ".jsonc":
		return "json"
	case ".sql":
		return "sql"
	case ".md", ".markdown":
		return "markdown"
	case ".sh", ".bash", ".zsh", ".ps1":
		return "shell"
	case ".java":
		return "java"
	case ".kt", ".kts":
		return "kotlin"
	case ".gradle", ".groovy":
		return "groovy"
	case ".js", ".jsx", ".ts", ".tsx":
		return "js"
	case ".go":
		return "go"
	}
	return "text"
}

var (
	reStrDouble  = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	reStrSingle  = regexp.MustCompile(`'(?:[^'\\]|\\.)*'`)
	reAnnotation = regexp.MustCompile(`@[A-Za-z_][\w.]*`)
	reNumber     = regexp.MustCompile(`\b\d+(?:\.\d+)?(?:[eE][+-]?\d+)?\b`)
	reXmlTag     = regexp.MustCompile(`</?[A-Za-z_][\w:.-]*`)
	reXmlAttr    = regexp.MustCompile(`\b[A-Za-z_:][\w:.-]*\s*=`)
	reYamlKey    = regexp.MustCompile(`^\s*(?:-\s+)?([A-Za-z0-9_.-]+)\s*:`)
	rePropKey    = regexp.MustCompile(`^\s*([^#!\s][^=:]*?)\s*[=:]`)
	reMdHeading  = regexp.MustCompile(`^\s*#{1,6}\s+.*$`)
	reMdCode     = regexp.MustCompile("`[^`]*`")
	reJsonKey    = regexp.MustCompile(`"(?:[^"\\]|\\.)*"\s*:`)
)

// 把 "name =" 这样的属性名裁到等号之前（Go 的 regexp 不支持 lookahead，
// 只能先连等号一起匹配，再在着色时把尾巴去掉）。
func trimAttrEqual(line string, start, end int) (int, int) {
	for end > start && (line[end-1] == '=' || line[end-1] == ' ' || line[end-1] == '\t') {
		end--
	}
	return start, end
}

var javaKeywords = `\b(public|private|protected|static|final|abstract|class|interface|enum|extends|implements|throws|throw|try|catch|finally|void|int|long|double|float|boolean|char|byte|short|if|else|for|while|do|switch|case|default|return|new|import|package|this|super|null|true|false|var|record|synchronized|volatile|transient|instanceof|break|continue|assert)\b`
var kotlinKeywords = `\b(fun|val|var|class|object|interface|data|sealed|override|open|internal|private|public|protected|when|is|in|as|if|else|for|while|do|return|try|catch|finally|throw|import|package|typealias|companion|init|suspend|inline|lateinit|by|null|true|false)\b`
var goKeywords = `\b(func|package|import|var|const|type|struct|interface|map|chan|go|defer|select|switch|case|default|if|else|for|range|return|break|continue|fallthrough|goto)\b`
var sqlKeywords = `(?i)\b(select|from|where|insert|into|update|delete|create|alter|drop|table|index|join|left|right|inner|outer|on|group|order|by|limit|offset|values|set|and|or|not|null|as|distinct|union|primary|key|foreign|references)\b`
var shellKeywords = `\b(if|then|else|elif|fi|for|do|done|while|case|esac|function|export|local|return|echo|cd|set|unset|read|shift)\b`

var keywordRes = map[string]*regexp.Regexp{
	"java":   regexp.MustCompile(javaKeywords),
	"kotlin": regexp.MustCompile(kotlinKeywords),
	"groovy": regexp.MustCompile(javaKeywords),
	"go":     regexp.MustCompile(goKeywords),
	"sql":    regexp.MustCompile(sqlKeywords),
	"shell":  regexp.MustCompile(shellKeywords),
}

// commentMarkers 返回该语言的行注释前缀与"整行注释"正则。
func commentStyle(lang string) (linePrefix string, fullLine bool) {
	switch lang {
	case "yaml", "properties", "shell":
		return "#", lang != "yaml" && lang != "properties"
	case "sql":
		return "--", false
	case "xml":
		return "", false // 只有 <!-- -->，单独处理
	case "markdown":
		return "", false
	}
	return "//", false
}

// highlightRanges 是纯函数：给出文本与语言，返回所有要着色的 token。
func highlightRanges(text, lang string) []hlRange {
	var out []hlRange
	text = strings.ReplaceAll(text, "\r\n", "\n")
	for row, line := range strings.Split(text, "\n") {
		out = append(out, lineRanges(row, line, lang)...)
	}
	return out
}

func lineRanges(row int, line string, lang string) []hlRange {
	if strings.TrimSpace(line) == "" {
		return nil
	}
	occupied := make([]bool, len(line))
	var out []hlRange
	add := func(start, end int, kind hlKind) {
		if start < 0 {
			start = 0
		}
		if end > len(line) {
			end = len(line)
		}
		if start >= end {
			return
		}
		for i := start; i < end; i++ {
			if occupied[i] {
				return
			}
		}
		for i := start; i < end; i++ {
			occupied[i] = true
		}
		out = append(out, hlRange{Row: row, Start: start, End: end, Kind: kind})
	}
	addAll := func(re *regexp.Regexp, kind hlKind) {
		for _, m := range re.FindAllStringIndex(line, -1) {
			add(m[0], m[1], kind)
		}
	}

	// 1. 整行注释优先：注释里出现的关键字/引号都不该再着色。
	if lang == "xml" {
		for _, m := range regexp.MustCompile(`<!--.*?-->`).FindAllStringIndex(line, -1) {
			add(m[0], m[1], hlComment)
		}
	} else if prefix, fullLine := commentStyle(lang); prefix != "" {
		idx := indexOutsideString(line, prefix)
		if idx >= 0 {
			if fullLine && strings.TrimSpace(line[:idx]) == "" {
				add(0, len(line), hlComment)
			} else {
				add(idx, len(line), hlComment)
			}
		}
	}

	switch lang {
	case "markdown":
		if loc := reMdHeading.FindStringIndex(line); loc != nil {
			add(loc[0], loc[1], hlHeading)
		}
		addAll(reMdCode, hlString)
	case "yaml":
		if m := reYamlKey.FindStringSubmatchIndex(line); m != nil {
			add(m[2], m[3], hlKey)
		}
	case "properties":
		if m := rePropKey.FindStringSubmatchIndex(line); m != nil {
			add(m[2], m[3], hlKey)
		}
	case "json":
		for _, m := range reJsonKey.FindAllStringIndex(line, -1) {
			// 只把键名本身（去掉冒号）算 key，值仍然走字符串着色。
			end := m[1] - 1
			for end > m[0] && unicode.IsSpace(rune(line[end-1])) {
				end--
			}
			add(m[0], end, hlKey)
		}
	case "xml":
		addAll(reXmlTag, hlTag)
		for _, m := range reXmlAttr.FindAllStringIndex(line, -1) {
			s, e := trimAttrEqual(line, m[0], m[1])
			add(s, e, hlKeyword)
		}
	}

	addAll(reStrDouble, hlString)
	addAll(reStrSingle, hlString)
	addAll(reAnnotation, hlAnnotation)
	if re, ok := keywordRes[lang]; ok && lang != "json" {
		addAll(re, hlKeyword)
	}
	addAll(reNumber, hlNumber)
	return out
}

// indexOutsideString 找注释标记第一次出现在字符串之外的位置。
func indexOutsideString(line, prefix string) int {
	inQuote := false
	var quoteChar byte
	for i := 0; i+len(prefix) <= len(line); i++ {
		c := line[i]
		if inQuote {
			if c == '\\' {
				i++
				continue
			}
			if c == quoteChar {
				inQuote = false
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = true
			quoteChar = c
			continue
		}
		if strings.HasPrefix(line[i:], prefix) {
			return i
		}
	}
	return -1
}

// ---- 颜色 ----

func darkVariant() bool {
	if a := fyne.CurrentApp(); a != nil && a.Settings() != nil {
		return a.Settings().ThemeVariant() == theme.VariantDark
	}
	return false
}

type hlColor struct{ light, dark color.Color }

var hlColors = map[hlKind]hlColor{
	hlComment:    {color.NRGBA{R: 0x2E, G: 0x7D, B: 0x32, A: 0xFF}, color.NRGBA{R: 0x7E, G: 0xC6, B: 0x99, A: 0xFF}},
	hlString:     {color.NRGBA{R: 0xA3, G: 0x15, B: 0x15, A: 0xFF}, color.NRGBA{R: 0xCE, G: 0x91, B: 0x78, A: 0xFF}},
	hlKeyword:    {color.NRGBA{R: 0x00, G: 0x00, B: 0xCC, A: 0xFF}, color.NRGBA{R: 0x56, G: 0x9C, B: 0xD6, A: 0xFF}},
	hlNumber:     {color.NRGBA{R: 0x09, G: 0x86, B: 0x58, A: 0xFF}, color.NRGBA{R: 0xB5, G: 0xCE, B: 0xA8, A: 0xFF}},
	hlAnnotation: {color.NRGBA{R: 0x79, G: 0x5E, B: 0x26, A: 0xFF}, color.NRGBA{R: 0xDC, G: 0xDC, B: 0xAA, A: 0xFF}},
	hlKey:        {color.NRGBA{R: 0x04, G: 0x51, B: 0xA5, A: 0xFF}, color.NRGBA{R: 0x9C, G: 0xDC, B: 0xFE, A: 0xFF}},
	hlTag:        {color.NRGBA{R: 0x80, G: 0x00, B: 0x00, A: 0xFF}, color.NRGBA{R: 0x4E, G: 0xC9, B: 0xB0, A: 0xFF}},
	hlHeading:    {color.NRGBA{R: 0x0B, G: 0x4F, B: 0x9E, A: 0xFF}, color.NRGBA{R: 0x6F, G: 0xC1, B: 0xFF, A: 0xFF}},
}

func highlightColor(kind hlKind) color.Color {
	c := hlColors[kind]
	if darkVariant() {
		return c.dark
	}
	return c.light
}

// applyHighlight 把纯函数算出的范围打到 TextGrid 上。
func applyHighlight(grid *widget.TextGrid, text, lang string) {
	for _, r := range highlightRanges(text, lang) {
		if r.End-1 < r.Start {
			continue
		}
		grid.SetStyleRange(r.Row, r.Start, r.Row, r.End-1, &widget.CustomTextGridStyle{FGColor: highlightColor(r.Kind)})
	}
}
