// Package llm is the LLM port of Argus: a small Provider interface plus
// two adapters (Ollama, local; Gemini, via API). The rest of the program
// only depends on the interface, so adding a provider means adding one
// file — nothing else changes.
//
// The LLM is an advisor, not an oracle: its findings are merged with
// the deterministic static findings and clearly marked source "llm".
// If the provider is unreachable or returns garbage, the review still
// completes with the static findings alone.
package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/DannyahIA/argus/internal/review"
)

// Provider reviews code excerpts and returns findings.
type Provider interface {
	// Name identifies the provider and model, e.g. "ollama (qwen2.5-coder:7b)".
	Name() string
	// Review asks the model to find issues in the given context.
	Review(ctx context.Context, req ReviewRequest) ([]review.Finding, error)
}

// Excerpt is one file (truncated) sent to the model as context.
type Excerpt struct {
	Path    string
	Content string // truncated to a bounded size by the caller
}

// ReviewRequest is everything the model needs for one review pass.
type ReviewRequest struct {
	Target         string
	StaticFindings []review.Finding
	Excerpts       []Excerpt
	// Context is a compact dependency-graph summary (packages,
	// entry points, how the excerpts connect), sized for small
	// local models. Empty when no graph was built.
	Context string
}

// BuildPrompt renders the request as a single prompt. The model is
// instructed to answer with ONLY a JSON array — no prose, no fences —
// so the output can be parsed mechanically.
func BuildPrompt(req ReviewRequest) string {
	var b strings.Builder
	b.WriteString("You are a senior code reviewer. Review the code excerpts below and report real issues only: bugs, security problems, error-handling gaps, concurrency issues, and clear maintainability problems.\n\n")
	b.WriteString("Rules:\n")
	b.WriteString("- Do NOT repeat the static findings already listed below.\n")
	b.WriteString("- Do NOT invent issues that are not visible in the excerpts.\n")
	b.WriteString("- Do NOT report style preferences as issues.\n")
	b.WriteString("- Return ONLY a JSON array, no prose, no markdown fences. Each element:\n")
	b.WriteString(`  {"severity": "info"|"warning"|"critical", "file": "path/relative", "line": 0, "category": "short-slug", "message": "what is wrong", "suggestion": "concrete fix"}` + "\n")
	b.WriteString("- Use line 0 when the issue is about the whole file.\n")
	b.WriteString("- Return an empty array [] if you find nothing.\n\n")

	if len(req.StaticFindings) > 0 {
		b.WriteString("Static findings already reported (do not repeat):\n")
		for _, f := range req.StaticFindings {
			loc := f.File
			if f.Line > 0 {
				loc = fmt.Sprintf("%s:%d", f.File, f.Line)
			}
			fmt.Fprintf(&b, "- [%s] %s: %s\n", f.Category, loc, f.Message)
		}
		b.WriteString("\n")
	}

	if req.Context != "" {
		b.WriteString("Repository dependency graph context (use it to understand how the excerpts connect; do not report issues about code you cannot see):\n")
		b.WriteString(req.Context)
		b.WriteString("\n")
	}

	for _, e := range req.Excerpts {
		fmt.Fprintf(&b, "=== %s ===\n%s\n\n", e.Path, e.Content)
	}
	return b.String()
}

// llmFinding is the wire shape the model is asked to return.
type llmFinding struct {
	Severity   string `json:"severity"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	Category   string `json:"category"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion"`
}

// ParseFindings extracts the JSON array from raw model output and
// converts it to review findings. Models often wrap JSON in fences
// or add a sentence around it, so the parser looks for the first '['
// and the last ']' instead of requiring a clean document.
func ParseFindings(raw string) ([]review.Finding, error) {
	parsed, err := extractArray(raw)
	if err != nil {
		return nil, err
	}
	findings := make([]review.Finding, 0, len(parsed))
	for _, p := range parsed {
		if strings.TrimSpace(p.Message) == "" || strings.TrimSpace(p.File) == "" {
			continue // skip empty entries instead of failing the batch
		}
		findings = append(findings, review.Finding{
			Severity:   review.ParseSeverity(p.Severity),
			File:       p.File,
			Line:       p.Line,
			Category:   firstNonEmpty(p.Category, "llm"),
			Message:    strings.TrimSpace(p.Message),
			Suggestion: strings.TrimSpace(p.Suggestion),
			Source:     "llm",
		})
	}
	return findings, nil
}

// extractArray finds the findings array inside free-form model
// output. Prose around it may contain brackets ("[REDACTED:...]",
// "[a.go]"), so every "[" is tried; the first non-empty array wins,
// and an empty one counts only if nothing better follows.
func extractArray(raw string) ([]llmFinding, error) {
	empty := false
	var lastErr error
	for i := 0; i < len(raw); i++ {
		if raw[i] != '[' {
			continue
		}
		var parsed []llmFinding
		if err := json.NewDecoder(strings.NewReader(raw[i:])).Decode(&parsed); err != nil {
			lastErr = err
			continue
		}
		if len(parsed) > 0 {
			return parsed, nil
		}
		empty = true
	}
	if empty {
		return nil, nil
	}
	if lastErr != nil {
		return nil, fmt.Errorf("could not parse model output as JSON: %w", lastErr)
	}
	return nil, fmt.Errorf("no JSON array found in model output")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
