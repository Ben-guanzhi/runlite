package logs

import "testing"

func TestExtractFailure_CausedBy(t *testing.T) {
	lines := []Line{
		{Text: "2024-01-01 Starting..."},
		{Text: "Caused by: java.lang.IllegalStateException: something bad"},
		{Text: "More context"},
	}
	got := ExtractFailure(lines)
	want := "Caused by: java.lang.IllegalStateException: something bad"
	if got != want {
		t.Fatalf("ExtractFailure: got %q want %q", got, want)
	}
}

func TestExtractFailure_AppFailed(t *testing.T) {
	lines := []Line{
		{Text: "APPLICATION FAILED TO START"},
		{Text: "Description: port already in use"},
		{Text: "Action: change server.port"},
		{Text: "More log"},
	}
	got := ExtractFailure(lines)
	// Should contain "APPLICATION FAILED TO START" and the next lines
	if got == "" {
		t.Fatal("ExtractFailure returned empty for APPLICATION FAILED TO START")
	}
}

func TestExtractFailure_WhatWentWrong(t *testing.T) {
	lines := []Line{
		{Text: "Some build output"},
		{Text: "What went wrong"},
		{Text: "Execution failed for task 'compile'"},
		{Text: "BUILD FAILURE"},
	}
	got := ExtractFailure(lines)
	if got == "" {
		t.Fatal("ExtractFailure returned empty for What went wrong")
	}
}

func TestExtractFailure_Empty(t *testing.T) {
	lines := []Line{{Text: "Normal startup log"}}
	got := ExtractFailure(lines)
	if got != "" {
		t.Fatalf("ExtractFailure on normal log should be empty, got %q", got)
	}
}

func TestExtractFailure_NoFailure(t *testing.T) {
	lines := []Line{
		{Text: "Started Application in 5 seconds"},
	}
	got := ExtractFailure(lines)
	if got != "" {
		t.Fatalf("ExtractFailure on successful start should be empty, got %q", got)
	}
}

func TestExtractFailure_LastCausedBy(t *testing.T) {
	// When there are multiple "Caused by:", the last one should be returned
	lines := []Line{
		{Text: "Caused by: first error"},
		{Text: "Some context"},
		{Text: "Caused by: second error"},
	}
	got := ExtractFailure(lines)
	want := "Caused by: second error"
	if got != want {
		t.Fatalf("ExtractFailure should return last Caused by, got %q want %q", got, want)
	}
}
