package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DannyahIA/argus/internal/review"
)

func TestBuildPromptContainsRulesAndExcerpts(t *testing.T) {
	req := ReviewRequest{
		Target: "/tmp/repo",
		StaticFindings: []review.Finding{
			{Severity: review.SeverityInfo, File: "a.go", Line: 3, Category: "todo", Message: "TODO left"},
		},
		Excerpts: []Excerpt{{Path: "a.go", Content: "package a\n// TODO: fix\n"}},
	}
	p := BuildPrompt(req)
	for _, want := range []string{
		"JSON array",
		"Do NOT repeat the static findings",
		"[todo] a.go:3: TODO left",
		"=== a.go ===",
		"package a",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt missing %q\n--- prompt ---\n%s", want, p)
		}
	}
}

func TestParseFindings(t *testing.T) {
	raw := "Here is my review:\n```json\n[{\"severity\": \"warning\", \"file\": \"a.go\", \"line\": 10, \"category\": \"error-handling\", \"message\": \"err ignored\", \"suggestion\": \"Check err.\"}]\n```\nDone."
	findings, err := ParseFindings(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("expected 1 finding, got %d", len(findings))
	}
	f := findings[0]
	if f.Severity != review.SeverityWarning || f.File != "a.go" || f.Line != 10 {
		t.Errorf("unexpected finding: %+v", f)
	}
	if f.Source != "llm" {
		t.Errorf("expected source llm, got %q", f.Source)
	}
}

func TestParseFindingsEmptyArray(t *testing.T) {
	findings, err := ParseFindings("[]")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected 0 findings, got %d", len(findings))
	}
}

func TestParseFindingsNoJSON(t *testing.T) {
	if _, err := ParseFindings("nothing to see here"); err == nil {
		t.Fatal("expected an error for output without a JSON array")
	}
}

func TestParseFindingsSkipsEmptyEntries(t *testing.T) {
	raw := `[{"severity": "info", "file": "", "line": 0, "message": ""}, {"severity": "info", "file": "b.go", "line": 0, "category": "x", "message": "note", "suggestion": ""}]`
	findings, err := ParseFindings(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 1 || findings[0].File != "b.go" {
		t.Fatalf("expected only the valid finding, got %+v", findings)
	}
}

func TestOllamaReviewWithStubServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/generate" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("could not decode request: %v", err)
		}
		if body["stream"] != false {
			t.Errorf("expected stream=false, got %v", body["stream"])
		}
		fmt.Fprint(w, `{"response": "[{\"severity\": \"critical\", \"file\": \"main.go\", \"line\": 1, \"category\": \"bug\", \"message\": \"nil deref\", \"suggestion\": \"Check nil.\"}]"}`)
	}))
	defer server.Close()

	p := NewOllama("test-model")
	p.Host = server.URL
	findings, err := p.Review(context.Background(), ReviewRequest{Target: "x"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 1 || findings[0].Severity != review.SeverityCritical {
		t.Fatalf("unexpected findings: %+v", findings)
	}
}

func TestOllamaReviewUnreachable(t *testing.T) {
	p := NewOllama("test-model")
	p.Host = "http://127.0.0.1:1" // nothing listens here
	_, err := p.Review(context.Background(), ReviewRequest{Target: "x"})
	if err == nil {
		t.Fatal("expected an error for unreachable Ollama")
	}
	if !strings.Contains(err.Error(), "ollama serve") {
		t.Errorf("error should explain how to start Ollama, got: %v", err)
	}
}

func TestGeminiRequiresAPIKey(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	if _, err := NewGemini("gemini-2.0-flash"); err == nil {
		t.Fatal("expected an error without GEMINI_API_KEY")
	} else if !strings.Contains(err.Error(), "GEMINI_API_KEY") {
		t.Errorf("error should mention GEMINI_API_KEY, got: %v", err)
	}
}

func TestGeminiReviewWithStubServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, ":generateContent") {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"candidates": [{"content": {"parts": [{"text": "[{\"severity\": \"warning\", \"file\": \"x.go\", \"line\": 5, \"category\": \"c\", \"message\": \"m\", \"suggestion\": \"s\"}]"}]}}]}`)
	}))
	defer server.Close()

	t.Setenv("GEMINI_API_KEY", "test-key")
	t.Setenv("GEMINI_API_BASE_URL", server.URL)
	g, err := NewGemini("gemini-2.0-flash")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	findings, err := g.Review(context.Background(), ReviewRequest{Target: "x"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 1 || findings[0].File != "x.go" {
		t.Fatalf("unexpected findings: %+v", findings)
	}
}

func TestBuildPromptIncludesGraphContext(t *testing.T) {
	req := ReviewRequest{
		Target:   "/tmp/repo",
		Context:  "Graph: 2 local packages.\nSelected context files (ranked):\n- main.go [static findings]\n",
		Excerpts: []Excerpt{{Path: "main.go", Content: "package main\n"}},
	}
	p := BuildPrompt(req)
	for _, want := range []string{"dependency graph context", "2 local packages", "=== main.go ==="} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt missing %q\n--- prompt ---\n%s", want, p)
		}
	}
	if strings.Index(p, "dependency graph context") > strings.Index(p, "=== main.go ===") {
		t.Error("graph context should come before the excerpts")
	}
}

func TestGeminiKeyNeverInTransportError(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "not-a-real-key-123")
	t.Setenv("GEMINI_API_BASE_URL", "http://127.0.0.1:1")
	g, err := NewGemini("m")
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.Review(context.Background(), ReviewRequest{})
	if err == nil || strings.Contains(err.Error(), "not-a-real-key-123") {
		t.Fatalf("key leaked or no error: %v", err)
	}
}

func TestParseFindingsIgnoresBracketsInProse(t *testing.T) {
	array := `[{"file":"a.go","message":"m"}]`
	for _, raw := range []string{
		array + "\nSee [REDACTED:api-key] above.",
		"Checked [a.go] and []. Result: " + array,
	} {
		if got, err := ParseFindings(raw); err != nil || len(got) != 1 {
			t.Errorf("%q: got %d, %v", raw, len(got), err)
		}
	}
}

func TestOllamaSendsContextWindow(t *testing.T) {
	var sent ollamaRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&sent)
		_, _ = w.Write([]byte(`{"response":"[]"}`))
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_HOST", srv.URL)
	t.Setenv("OLLAMA_NUM_CTX", "")
	if _, err := NewOllama("m").Review(context.Background(), ReviewRequest{}); err != nil {
		t.Fatal(err)
	}
	if sent.Options.NumCtx < 8192 {
		t.Fatalf("num_ctx = %d", sent.Options.NumCtx)
	}
}

// --- Narration tests -----------------------------------------------

func narrationFindings() []review.Finding {
	// Deliberately not in severity order: the prompt must reorder.
	return []review.Finding{
		{Severity: review.SeverityInfo, File: "internal/store/store.go", Line: 10,
			Category: "unused-export", Source: "static",
			Message:    "exported function Unused has 0 incoming call/reference edges",
			Suggestion: "Unexport or remove it."},
		{Severity: review.SeverityCritical, File: "main.go", Line: 42,
			Category: "bug", Source: "static",
			Message:    "nil dereference on the error path",
			Suggestion: "Check the error before using the value."},
		{Severity: review.SeverityWarning, File: "hub/hub.go", Line: 0,
			Category: "high-coupling", Source: "static",
			Message:    "package example.com/hub imports 9 distinct local packages (median 0)",
			Suggestion: "Split the package by responsibility."},
	}
}

func TestBuildNarrationPromptCompleteAndForbidsInvention(t *testing.T) {
	findings := narrationFindings()
	p := BuildNarrationPrompt(findings, "3 local packages, 12 files, 40 symbols, 90 edges")
	for _, want := range []string{
		// Every finding, numbered, with severity/location/category/evidence.
		"1. [critical] main.go:42 [bug]",
		"Evidence: nil dereference on the error path",
		"Suggestion: Check the error before using the value.",
		"2. [warning] hub/hub.go (whole file; cite the path with no line number) [high-coupling]",
		"imports 9 distinct local packages (median 0)",
		"3. [info] internal/store/store.go:10 [unused-export]",
		// The prohibition, in so many words.
		"Do NOT invent a finding, a file, a line number",
		"Do NOT cite any file:line location that is not listed below",
		"Do NOT drop, merge away or downgrade a finding",
		// Writing instructions: severity order, grouping, senior tone.
		"critical first, then warning, then info",
		"group findings by theme",
		"Senior tone",
		// Graph summary is context, not a findings source.
		"3 local packages, 12 files",
		"NOT a source of findings",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("narration prompt missing %q\n--- prompt ---\n%s", want, p)
		}
	}
	// Severity order in the numbered list, whatever the input order.
	if strings.Index(p, "1. [critical]") > strings.Index(p, "2. [warning]") ||
		strings.Index(p, "2. [warning]") > strings.Index(p, "3. [info]") {
		t.Errorf("findings not numbered critical > warning > info:\n%s", p)
	}
	// The caller's slice must not be reordered.
	if findings[0].Category != "unused-export" {
		t.Errorf("BuildNarrationPrompt mutated its input: %+v", findings)
	}
}

func TestBuildNarrationPromptEmptyFindings(t *testing.T) {
	p := BuildNarrationPrompt(nil, "")
	for _, want := range []string{"Findings: none", "Do not invent issues"} {
		if !strings.Contains(p, want) {
			t.Errorf("empty narration prompt missing %q\n--- prompt ---\n%s", want, p)
		}
	}
}

func TestNarratorWithStubCompletion(t *testing.T) {
	var gotPrompt string
	narrator := NewNarrator(func(ctx context.Context, prompt string) (string, error) {
		gotPrompt = prompt
		return "Fix the nil dereference at main.go:42 first [#1]. " +
			"The hub package (hub/hub.go) imports 9 local packages [#2], " +
			"and Unused at internal/store/store.go:10 is dead code [#3].", nil
	})
	text, err := narrator.Narrate(context.Background(), narrationFindings(), "3 local packages")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(text, "main.go:42") {
		t.Errorf("narration text not returned as-is: %q", text)
	}
	// The stub received the constrained prompt, findings included.
	for _, want := range []string{"Do NOT invent", "1. [critical] main.go:42", "3 local packages"} {
		if !strings.Contains(gotPrompt, want) {
			t.Errorf("prompt sent to completion missing %q", want)
		}
	}
}

func TestNarratorRefusesInventedCitations(t *testing.T) {
	narrator := NewNarrator(func(ctx context.Context, prompt string) (string, error) {
		return "Also, secret.go:99 leaks credentials.", nil
	})
	text, err := narrator.Narrate(context.Background(), narrationFindings(), "")
	if err == nil {
		t.Fatal("expected an error for a narration citing an invented location")
	}
	if text != "" {
		t.Errorf("refused narration must not be returned, got %q", text)
	}
	if !strings.Contains(err.Error(), "secret.go:99") {
		t.Errorf("error should name the invented citation: %v", err)
	}
}

func TestNarratorCompletionErrorAndNil(t *testing.T) {
	boom := fmt.Errorf("model unreachable")
	narrator := NewNarrator(func(ctx context.Context, prompt string) (string, error) {
		return "", boom
	})
	if _, err := narrator.Narrate(context.Background(), narrationFindings(), ""); err != boom {
		t.Fatalf("completion error not propagated: %v", err)
	}
	if _, err := NewNarrator(nil).Narrate(context.Background(), nil, ""); err == nil {
		t.Fatal("nil completion must error, not narrate nothing")
	}
}

func TestValidateNarrationCatchesInventedAndAcceptsValid(t *testing.T) {
	findings := narrationFindings()

	valid := "Start at main.go:42 [#1]; then `internal/store/store.go:10`. " +
		"Reviewed at 12:30, warning: 3 findings in total."
	if invented := ValidateNarration(valid, findings); len(invented) != 0 {
		t.Errorf("valid narration flagged: %v", invented)
	}
	// Extra leading directories and ./ still name the same location.
	if invented := ValidateNarration("see ./main.go:42 and repo/internal/store/store.go:10", findings); len(invented) != 0 {
		t.Errorf("same-location citations flagged: %v", invented)
	}

	inventedText := "The real bug is at main.go:42, but also check other.go:7, " +
		"main.go:43 (wrong line), hub/hub.go:1 (line invented for a whole-file finding) " +
		"and other.go:7 again."
	invented := ValidateNarration(inventedText, findings)
	want := []string{"other.go:7", "main.go:43", "hub/hub.go:1"}
	if fmt.Sprint(invented) != fmt.Sprint(want) {
		t.Errorf("invented citations = %v, want %v (deduplicated, in order)", invented, want)
	}

	// A range is not an exact finding location.
	if invented := ValidateNarration("see main.go:42-50", findings); len(invented) != 1 {
		t.Errorf("range citation should be flagged, got %v", invented)
	}
	// No findings: every citation is invented.
	if invented := ValidateNarration("see main.go:42", nil); len(invented) != 1 {
		t.Errorf("citation with no findings should be flagged, got %v", invented)
	}
}
