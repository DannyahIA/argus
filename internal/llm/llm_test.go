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
