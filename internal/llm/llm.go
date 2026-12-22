// Package llm is the LLM port of Argus: a small Provider interface plus
// two adapters (Ollama, local; Gemini, via API). The rest of the program
// only depends on the interface, so adding a provider means adding one
// file — nothing else changes.
//
// The LLM is an advisor, not an oracle: its findings are merged with
// the deterministic static findings and clearly marked source "llm".
// If the provider is unreachable or returns garbage, the review still
// completes with the static findings alone.
//
// The v4 direction inverts that relationship: Argus's deterministic
// rules produce the findings and the LLM only narrates them (see
// Narrator below), forbidden from inventing findings of its own.
package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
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

// --- Narration -----------------------------------------------------
//
// Argus is the reviewer; the LLM is only its narrator. The
// deterministic rules (graph findings, static checks) decide what is
// wrong and carry the evidence. The model's job is to turn that
// fixed list into the text a senior reviewer would write — grouped,
// prioritized, explained — without adding, dropping or embellishing
// a single finding. Provider.Review above is the older contract
// (the model proposes findings as JSON); Narrator is the v4
// contract (the model narrates findings Argus already made). Both
// coexist until the CLI switches over.

// Narrator turns a fixed list of findings into human review text.
type Narrator interface {
	// Narrate returns prose covering exactly the given findings.
	// graphSummary is context for phrasing only, never a source of
	// findings. Implementations must refuse (return an error) a
	// narration that cites a file:line outside the findings, rather
	// than hand back text that invents locations.
	Narrate(ctx context.Context, findings []review.Finding, graphSummary string) (string, error)
}

// CompletionFunc is one prompt -> text round trip to a model. The
// narrator is built over a function instead of over Provider because
// Provider.Review is findings-shaped: both adapters' transports are
// prompt->text internally, but Review parses that text as findings
// JSON, so it cannot carry prose narration. Passing the transport as
// a function keeps this change inside llm.go — no provider file
// changes — and a future refactor can expose each provider's
// generate step as a CompletionFunc without touching the narrator.
type CompletionFunc func(ctx context.Context, prompt string) (string, error)

type completionNarrator struct {
	complete CompletionFunc
}

// NewNarrator builds a Narrator over a completion function. A nil
// function yields a narrator whose Narrate always errors, so a
// misconfigured caller fails loudly instead of narrating nothing.
func NewNarrator(complete CompletionFunc) Narrator {
	return completionNarrator{complete: complete}
}

// Narrate implements Narrator: build the constrained prompt, run one
// completion, then validate the citations before returning anything.
func (n completionNarrator) Narrate(ctx context.Context, findings []review.Finding, graphSummary string) (string, error) {
	if n.complete == nil {
		return "", fmt.Errorf("llm: narrator has no completion function")
	}
	text, err := n.complete(ctx, BuildNarrationPrompt(findings, graphSummary))
	if err != nil {
		return "", err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", fmt.Errorf("llm: narration came back empty")
	}
	if invented := ValidateNarration(text, findings); len(invented) > 0 {
		return "", fmt.Errorf("llm: narration cites locations outside the findings list (%s); refusing to return it",
			strings.Join(invented, ", "))
	}
	return text, nil
}

// BuildNarrationPrompt renders the narration contract: the findings
// numbered in severity order (critical, then warning, then info),
// each with severity, exact location, category, evidence (the
// finding's message) and suggestion, under rules that forbid
// inventing anything outside the list.
//
// The numbering is the prompt's own: findings are sorted into a copy
// first, so the caller's slice is never mutated and the order the
// model must follow does not depend on the order rules emitted.
func BuildNarrationPrompt(findings []review.Finding, graphSummary string) string {
	ordered := append([]review.Finding{}, findings...)
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if a.Severity != b.Severity {
			return a.Severity > b.Severity
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Category != b.Category {
			return a.Category < b.Category
		}
		return a.Message < b.Message
	})

	var b strings.Builder
	b.WriteString("You are a senior code reviewer writing up a review that has already been done. " +
		"The findings below are final: a deterministic analysis produced them, with evidence. " +
		"Your only job is to narrate them as clear, direct review text a senior engineer would write.\n\n")

	b.WriteString("Hard rules:\n")
	b.WriteString("- Narrate ONLY the numbered findings below. Do NOT invent a finding, a file, a line number, a category, a severity or a number that is not in the list.\n")
	b.WriteString("- Do NOT cite any file:line location that is not listed below, exactly as listed. Do not cite locations from the graph summary.\n")
	b.WriteString("- Do NOT drop, merge away or downgrade a finding, and do not upgrade one either: keep each finding's severity as given.\n")
	b.WriteString("- Base every recommendation on the finding's suggestion. If a finding has no suggestion, say it needs investigation; do not invent a specific fix.\n")
	b.WriteString("- If the list is empty, say plainly that there are no findings. Do not invent issues to fill the space.\n\n")

	b.WriteString("How to write it:\n")
	b.WriteString("- Order by severity: critical first, then warning, then info. Within a severity, group findings by theme (for example coupling, dead code, cycles) instead of repeating them one by one mechanically.\n")
	b.WriteString("- For each finding or group, say what is wrong, why it matters, and the concrete next step. Use the evidence numbers given; do not round them into different numbers.\n")
	b.WriteString("- Cite the exact location of every finding you mention, as path:line when a line is given, or as the plain path when the finding is about the whole file. Refer to findings by their number too, like [#1].\n")
	b.WriteString("- Senior tone: direct, specific, no filler, no praise padding, no hedging beyond what the evidence states. Short paragraphs or a short list per theme. Plain text or Markdown; no JSON.\n\n")

	if strings.TrimSpace(graphSummary) != "" {
		b.WriteString("Repository graph summary (context for phrasing only — it is NOT a source of findings, and you must not cite locations from it):\n")
		b.WriteString(strings.TrimSpace(graphSummary))
		b.WriteString("\n\n")
	}

	if len(ordered) == 0 {
		b.WriteString("Findings: none. The deterministic analysis found nothing to report.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Findings (%d), in the order you must cover them:\n", len(ordered))
	for i, f := range ordered {
		fmt.Fprintf(&b, "%d. [%s] %s [%s]\n", i+1, f.Severity, narrationLocation(f), f.Category)
		fmt.Fprintf(&b, "   Evidence: %s\n", strings.TrimSpace(f.Message))
		if strings.TrimSpace(f.Suggestion) != "" {
			fmt.Fprintf(&b, "   Suggestion: %s\n", strings.TrimSpace(f.Suggestion))
		} else {
			b.WriteString("   Suggestion: (none given — say it needs investigation)\n")
		}
	}
	return b.String()
}

// narrationLocation renders a finding's location exactly as the
// model must cite it, making the whole-file and repository-wide
// cases explicit so no line number gets invented for them.
func narrationLocation(f review.Finding) string {
	switch {
	case f.File == "":
		return "(repository-wide; no file or line to cite)"
	case f.Line > 0:
		return fmt.Sprintf("%s:%d", f.File, f.Line)
	default:
		return fmt.Sprintf("%s (whole file; cite the path with no line number)", f.File)
	}
}

// citationPattern matches path:line citations in prose: a path with
// at least one slash, or a bare filename with an extension, followed
// by :line and an optional -end range. Requiring a slash or an
// extension keeps times ("12:30"), ratios and "warning: 3 findings"
// from being read as citations. A range is captured whole so it can
// be rejected: findings cite one exact line, never a range.
var citationPattern = regexp.MustCompile(
	`(?:[A-Za-z0-9_.\-]+/)+[A-Za-z0-9_.\-]+:\d+(?:-\d+)?` +
		`|[A-Za-z0-9_\-]+\.[A-Za-z][A-Za-z0-9]*:\d+(?:-\d+)?`)

// ValidateNarration extracts every path:line citation from a
// narration and returns those that are not the location of any given
// finding, deduplicated in order of appearance. An empty result
// means every cited location is real.
//
// What this can and cannot prove, stated plainly: it catches the
// most damaging hallucination — an invented or misremembered
// location — including a real file cited at a line no finding has,
// and a line invented for a whole-file finding. It cannot catch an
// invented issue described at a real location, or prose with no
// citation at all; the prompt's hard rules are the defense there,
// and this check is the mechanical backstop for locations.
//
// A citation with extra leading directories ("repo/internal/x.go:4"
// for a finding at "internal/x.go:4") counts as the same location,
// as does a leading "./".
func ValidateNarration(text string, findings []review.Finding) []string {
	allowed := map[string]bool{}
	for _, f := range findings {
		if f.File != "" && f.Line > 0 {
			allowed[fmt.Sprintf("%s:%d", f.File, f.Line)] = true
		}
	}
	var invented []string
	seen := map[string]bool{}
	for _, citation := range citationPattern.FindAllString(text, -1) {
		normalized := strings.TrimPrefix(citation, "./")
		if allowed[normalized] || seen[citation] {
			continue
		}
		// Same location with extra leading directories.
		sameLocation := false
		for loc := range allowed {
			if strings.HasSuffix(normalized, "/"+loc) {
				sameLocation = true
				break
			}
		}
		if sameLocation {
			continue
		}
		seen[citation] = true
		invented = append(invented, citation)
	}
	return invented
}
