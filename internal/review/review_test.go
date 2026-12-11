package review

import (
	"strings"
	"testing"
	"time"
)

func TestSeverityString(t *testing.T) {
	if SeverityCritical.String() != "critical" {
		t.Errorf("expected critical, got %q", SeverityCritical.String())
	}
	if SeverityWarning.String() != "warning" {
		t.Errorf("expected warning, got %q", SeverityWarning.String())
	}
	if SeverityInfo.String() != "info" {
		t.Errorf("expected info, got %q", SeverityInfo.String())
	}
}

func TestParseSeverity(t *testing.T) {
	cases := []struct {
		in   string
		want Severity
	}{
		{"critical", SeverityCritical},
		{"CRITICAL", SeverityCritical},
		{" warning ", SeverityWarning},
		{"info", SeverityInfo},
		{"whatever", SeverityInfo}, // unknown defaults to info, never errors
		{"", SeverityInfo},
	}
	for _, c := range cases {
		if got := ParseSeverity(c.in); got != c.want {
			t.Errorf("ParseSeverity(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestReportCountsAndHasCritical(t *testing.T) {
	r := &Report{Findings: []Finding{
		{Severity: SeverityInfo},
		{Severity: SeverityWarning},
		{Severity: SeverityWarning},
		{Severity: SeverityCritical},
	}}
	info, warning, critical := r.Counts()
	if info != 1 || warning != 2 || critical != 1 {
		t.Fatalf("counts = %d/%d/%d, want 1/2/1", info, warning, critical)
	}
	if !r.HasCritical() {
		t.Fatal("expected HasCritical() == true")
	}
	empty := &Report{}
	if empty.HasCritical() {
		t.Fatal("empty report must not have critical findings")
	}
}

func TestSortFindings(t *testing.T) {
	findings := []Finding{
		{Severity: SeverityInfo, File: "b.go", Line: 1},
		{Severity: SeverityCritical, File: "z.go", Line: 9},
		{Severity: SeverityWarning, File: "a.go", Line: 5},
		{Severity: SeverityCritical, File: "a.go", Line: 2},
		{Severity: SeverityCritical, File: "a.go", Line: 1},
	}
	SortFindings(findings)
	want := []struct {
		sev  Severity
		file string
		line int
	}{
		{SeverityCritical, "a.go", 1},
		{SeverityCritical, "a.go", 2},
		{SeverityCritical, "z.go", 9},
		{SeverityWarning, "a.go", 5},
		{SeverityInfo, "b.go", 1},
	}
	for i, w := range want {
		got := findings[i]
		if got.Severity != w.sev || got.File != w.file || got.Line != w.line {
			t.Fatalf("position %d: got %+v, want %+v", i, got, w)
		}
	}
}

func TestRenderMarkdown(t *testing.T) {
	r := &Report{
		Target:       "/tmp/example",
		GeneratedAt:  time.Date(2026, 12, 10, 19, 0, 0, 0, time.UTC),
		Provider:     "static-only",
		FilesScanned: 4,
		FilesSkipped: 1,
		Findings: []Finding{
			{Severity: SeverityCritical, File: "main.go", Line: 42, Category: "go-test", Message: "TestFoo fails", Suggestion: "Run go test ./... and fix it.", Source: "static"},
			{Severity: SeverityInfo, File: "util.go", Line: 7, Category: "todo", Message: "TODO left in code", Suggestion: "Track it as an issue.", Source: "static"},
		},
	}
	out := RenderMarkdown(r)
	for _, want := range []string{
		"# Argus Code Review — /tmp/example",
		"**Provider:** static-only",
		"**Files scanned:** 4 (1 skipped)",
		"**Findings:** 1 critical, 0 warning, 1 info",
		"## Critical",
		"**main.go:42** `[go-test]` TestFoo fails",
		"Suggestion: Run go test ./... and fix it.",
		"## Info",
		"**util.go:7** `[todo]` TODO left in code",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered report missing %q\n--- rendered ---\n%s", want, out)
		}
	}
}

func TestRenderMarkdownNoFindings(t *testing.T) {
	r := &Report{Target: "x", GeneratedAt: time.Now(), Provider: "static-only"}
	out := RenderMarkdown(r)
	if !strings.Contains(out, "No findings — nice work.") {
		t.Errorf("expected empty-findings message, got:\n%s", out)
	}
}

func TestRenderMarkdownIncludesLLMNote(t *testing.T) {
	r := &Report{
		Target:      "x",
		GeneratedAt: time.Now(),
		Provider:    "static-only",
		LLMNote:     "LLM review skipped: Ollama is not reachable.",
	}
	out := RenderMarkdown(r)
	if !strings.Contains(out, "LLM review skipped: Ollama is not reachable.") {
		t.Errorf("expected LLM note in report, got:\n%s", out)
	}
}

func TestRenderMarkdownIncludesGraphLine(t *testing.T) {
	r := &Report{
		Target: "x", GeneratedAt: time.Now(), Provider: "static-only",
		Graph: "3 local packages (+2 external), 4 files, 9 symbols, 12 edges",
	}
	out := RenderMarkdown(r)
	if !strings.Contains(out, "- **Graph:** 3 local packages") {
		t.Errorf("expected graph line in report, got:\n%s", out)
	}
}
