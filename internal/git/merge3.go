package git

// 3-way 逐块合并：把 git 写进文件的冲突标记切成块，每一块单独选择
// ours / theirs / both。IDEA 的 Merge 对话框做的是同一件事，只是它有可视化
// 三栏；这里给的是“块 + 选择”，够把冲突解掉，且不需要自绘 diff 控件。
//
// 明确不做：语法级合并、重命名感知。块里就是原始文本。

import (
	"fmt"
	"strings"
)

// ConflictBlock 是一个冲突块。Line 是 <<<<<<< 在原文件里的 1 基行号。
type ConflictBlock struct {
	Index       int    `json:"index"`
	Line        int    `json:"line"`
	Ours        string `json:"ours"`
	Base        string `json:"base,omitempty"`
	Theirs      string `json:"theirs"`
	OursLabel   string `json:"oursLabel,omitempty"`
	BaseLabel   string `json:"baseLabel,omitempty"`
	TheirsLabel string `json:"theirsLabel,omitempty"`
	HasBase     bool   `json:"hasBase"`
}

// ConflictFile 是一个文件的冲突视图。Blocks 为空表示没有冲突标记。
type ConflictFile struct {
	Path   string          `json:"path"`
	Blocks []ConflictBlock `json:"blocks"`
	Lines  int             `json:"lines"`
}

// ParseConflicts 按冲突标记切块。没有 <<<<<<< 的文件返回空 Blocks。
func ParseConflicts(path, content string) *ConflictFile {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	cf := &ConflictFile{Path: path, Lines: len(lines)}
	for i := 0; i < len(lines); i++ {
		if !strings.HasPrefix(lines[i], "<<<<<<<") {
			continue
		}
		block := ConflictBlock{Index: len(cf.Blocks), Line: i + 1, OursLabel: markerLabel(lines[i])}
		ours := []string{}
		base := []string{}
		theirs := []string{}
		section := "ours"
		j := i + 1
		closed := false
		for ; j < len(lines); j++ {
			line := lines[j]
			switch {
			case section == "ours" && strings.HasPrefix(line, "|||||||"):
				section = "base"
				block.HasBase = true
				block.BaseLabel = markerLabel(line)
			case strings.HasPrefix(line, "=======") && section != "theirs":
				section = "theirs"
			case strings.HasPrefix(line, ">>>>>>>") && section == "theirs":
				block.TheirsLabel = markerLabel(line)
				closed = true
			default:
				switch section {
				case "ours":
					ours = append(ours, line)
				case "base":
					base = append(base, line)
				default:
					theirs = append(theirs, line)
				}
			}
			if closed {
				break
			}
		}
		if !closed {
			// 没闭合的标记多半是文件被截断：原样跳过，不假装能解析。
			continue
		}
		block.Ours = strings.Join(ours, "\n")
		block.Base = strings.Join(base, "\n")
		block.Theirs = strings.Join(theirs, "\n")
		cf.Blocks = append(cf.Blocks, block)
		i = j
	}
	return cf
}

// markerLabel 取 ">>>>>>> branch" 后面的那段文字。
func markerLabel(line string) string {
	fields := strings.SplitN(line, " ", 2)
	if len(fields) < 2 {
		return ""
	}
	return strings.TrimSpace(fields[1])
}

// ConflictChoices 是逐块解决时允许的选择。
const (
	ChoiceOurs   = "ours"
	ChoiceTheirs = "theirs"
	ChoiceBoth   = "both"
	ChoiceSkip   = "skip"
)

// ResolveConflicts 按 choices 重写文件内容。choices 必须与冲突块一一对应；
// skip 表示保留原冲突标记。返回新内容与剩余冲突块数。
func ResolveConflicts(content string, choices []string) (string, int, error) {
	eol := "\n"
	if strings.Contains(content, "\r\n") {
		eol = "\r\n"
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	blocks := ParseConflicts("", content).Blocks
	if len(choices) != len(blocks) {
		return "", len(blocks), fmt.Errorf("有 %d 个冲突块，但给了 %d 个选择", len(blocks), len(choices))
	}
	byLine := map[int]int{} // <<<<<<< 行（0 基）→ 块下标
	for _, b := range blocks {
		byLine[b.Line-1] = b.Index
	}

	var out []string
	for i := 0; i < len(lines); i++ {
		idx, ok := byLine[i]
		if !ok {
			out = append(out, lines[i])
			continue
		}
		// 找到这个块的结束行（>>>>>>>）。
		end := i + 1
		for end < len(lines) && !strings.HasPrefix(lines[end], ">>>>>>>") {
			end++
		}
		if end >= len(lines) {
			out = append(out, lines[i:]...)
			break
		}
		choice := strings.ToLower(strings.TrimSpace(choices[idx]))
		b := blocks[idx]
		switch choice {
		case ChoiceOurs:
			out = appendLines(out, b.Ours)
		case ChoiceTheirs:
			out = appendLines(out, b.Theirs)
		case ChoiceBoth:
			out = appendLines(out, b.Ours)
			out = appendLines(out, b.Theirs)
		case ChoiceSkip, "":
			out = append(out, lines[i:end+1]...)
		default:
			return "", len(blocks), fmt.Errorf("第 %d 个冲突块的选择 %q 无效（可用 ours/theirs/both/skip）", idx+1, choice)
		}
		i = end
	}
	resolved := strings.Join(out, "\n")
	if eol == "\r\n" {
		resolved = strings.ReplaceAll(resolved, "\n", "\r\n")
	}
	remaining := len(ParseConflicts("", resolved).Blocks)
	return resolved, remaining, nil
}

func appendLines(dst []string, text string) []string {
	if text == "" {
		return append(dst, "")
	}
	return append(dst, strings.Split(text, "\n")...)
}
