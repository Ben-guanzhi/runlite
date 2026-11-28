package lsp

import (
	"encoding/json"
	"testing"
)

// TestParseCompletionForms 覆盖 CompletionList、裸数组、textEdit 与 snippet。
func TestParseCompletionForms(t *testing.T) {
	list := `{"isIncomplete":false,"items":[
		{"label":"findById","kind":2,"detail":"UserRepository","insertText":"findById"},
		{"label":"userService","kind":5,"textEdit":{"newText":"userService"}},
		{"label":"log","kind":5,"insertText":"log(${1:msg})","insertTextFormat":2}
	]}`
	items := parseCompletion(json.RawMessage(list))
	if len(items) != 3 {
		t.Fatalf("候选数 = %d, 期望 3: %+v", len(items), items)
	}
	if items[0].Insert != "findById" || items[0].Detail != "UserRepository" || items[0].Kind != 2 {
		t.Errorf("普通候选解析错: %+v", items[0])
	}
	if items[1].Insert != "userService" {
		t.Errorf("textEdit.newText 没被采用: %+v", items[1])
	}
	if items[2].Insert != "log(msg)" {
		t.Errorf("snippet 没被压平: %q", items[2].Insert)
	}

	plain := parseCompletion(json.RawMessage(`[{"label":"foo"}]`))
	if len(plain) != 1 || plain[0].Insert != "foo" {
		t.Errorf("裸数组解析错: %+v", plain)
	}
	if got := parseCompletion(json.RawMessage(`null`)); got != nil {
		t.Errorf("null 应返回 nil, 得到 %+v", got)
	}
}

func TestStripSnippet(t *testing.T) {
	cases := map[string]string{
		"log(${1:msg})":        "log(msg)",
		"foo($1)":              "foo()",
		"${1|a,b|}":            "a",
		"plain":                "plain",
		`price\$1`:             "price$1",
		"call(${1:x}, ${2:y})": "call(x, y)",
		"no ${end":             "no ${end",
	}
	for in, want := range cases {
		if got := stripSnippet(in); got != want {
			t.Errorf("stripSnippet(%q) = %q, 期望 %q", in, got, want)
		}
	}
}
