// Package review is the domain core of Argus: findings, reports and
// rendering. It has no dependencies on the outside world — no I/O, no
// network, no LLM. Everything here is pure and unit-testable.
package review

import (
	"sort"
	"strings"
	"time"
)

// Severity ranks how much a finding matters.
type Severity int

const (
	// SeverityInfo is a note: worth knowing, not a problem by itself.
	SeverityInfo Severity = iota
	// SeverityWarning is something that should be fixed.
	SeverityWarning
	// SeverityCritical is something that must be fixed (a failing test,
	// a real bug, a security issue).
	SeverityCritical
)

// String renders the severity as the lowercase token used in the
// Markdown report and in the LLM JSON contract.
func (s Severity) String() string {
	switch s {
	case SeverityCritical:
		return "critical"
	case SeverityWarning:
		return "warning"
	default:
		return "info"
	}
}

// ParseSeverity converts a lowercase severity token back into a
// Severity. Unknown values default to info, never to an error — a
// provider returning a weird token must not break the whole review.
func ParseSeverity(s string) Severity {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical":
		return SeverityCritical
	case "warning":
		return SeverityWarning
	default:
		return SeverityInfo
	}
}

// Finding is a single review observation.
type Finding struct {
	Severity   Severity
	File       string // path relative to the reviewed repository root
	Line       int    // 1-based; 0 when the finding is about the whole file
	Category   string // e.g. "todo", "long-function", "go-vet", "llm"
	Message    string // what is wrong / worth noting
	Suggestion string // concrete next step; may be empty
	Source     string // "static" or "llm"
}

// CutFile is a relevant file the LLM context budget excluded. The
// report lists them so the model's blind spot is explicit.
type CutFile struct {
	Path   string
	Score  int
	Reason string
}

// Report is the complete result of reviewing one repository.
type Report struct {
	Target       string    // repository path as given on the command line
	GeneratedAt  time.Time // UTC
	Provider     string    // e.g. "ollama (qwen2.5-coder:7b)", "gemini (gemini-2.0-flash)", "static-only"
	LLMNote      string    // set when the LLM step was skipped or failed, explaining why
	FilesScanned int
	FilesSkipped int
	Graph        string    // one-line dependency-graph summary; empty when not built
	Cut          []CutFile // relevant files cut by the context budget, ranked
	Truncated    []string  // selected files only partially inside the budget
	Findings     []Finding
	Narrative    string // LLM narration of Findings; never a source of findings
}

// Counts returns the number of findings per severity.
func (r *Report) Counts() (info, warning, critical int) {
	for _, f := range r.Findings {
		switch f.Severity {
		case SeverityCritical:
			critical++
		case SeverityWarning:
			warning++
		default:
			info++
		}
	}
	return info, warning, critical
}

// HasCritical reports whether a deterministic check found something
// critical. The CLI uses this for its exit code; model findings are
// advisory, since they can be hallucinated or prompt-injected.
func (r *Report) HasCritical() bool {
	for _, f := range r.Findings {
		if f.Severity == SeverityCritical && f.Source != "llm" {
			return true
		}
	}
	return false
}

// SortFindings orders findings deterministically: critical first, then
// warning, then info; within a severity, by file path and line number.
func SortFindings(findings []Finding) {
	sort.SliceStable(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.Severity != b.Severity {
			return a.Severity > b.Severity
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Category < b.Category
	})
}
