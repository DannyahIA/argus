package review

import (
	"fmt"
	"strings"
)

// RenderMarkdown renders a Report as a Markdown document. The output is
// meant to be pasted into a PR, an issue, or read in a terminal — plain
// Markdown, no HTML.
func RenderMarkdown(r *Report) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# Argus Code Review — %s\n\n", r.Target)
	fmt.Fprintf(&b, "- **Generated:** %s\n", r.GeneratedAt.UTC().Format("2006-01-02 15:04 UTC"))
	fmt.Fprintf(&b, "- **Provider:** %s\n", r.Provider)
	fmt.Fprintf(&b, "- **Files scanned:** %d (%d skipped)\n", r.FilesScanned, r.FilesSkipped)
	if r.Graph != "" {
		fmt.Fprintf(&b, "- **Graph:** %s\n", r.Graph)
	}

	info, warning, critical := r.Counts()
	fmt.Fprintf(&b, "- **Findings:** %d critical, %d warning, %d info\n", critical, warning, info)

	if r.LLMNote != "" {
		fmt.Fprintf(&b, "\n> %s\n", r.LLMNote)
	}

	if r.Narrative != "" {
		b.WriteString("\n## Review\n\n")
		b.WriteString(strings.TrimSpace(r.Narrative))
		b.WriteString("\n")
	}

	if len(r.Findings) == 0 {
		b.WriteString("\nNo findings — nice work.\n")
		writeContext(&b, r)
		return b.String()
	}

	writeFindings(&b, r.Findings)
	writeContext(&b, r)
	return b.String()
}

func writeFindings(b *strings.Builder, findings []Finding) {
	for _, sev := range []Severity{SeverityCritical, SeverityWarning, SeverityInfo} {
		group := filterBySeverity(findings, sev)
		if len(group) == 0 {
			continue
		}
		fmt.Fprintf(b, "\n## %s\n\n", capitalize(sev.String()))
		for _, f := range group {
			loc := f.File
			if f.Line > 0 {
				loc = fmt.Sprintf("%s:%d", f.File, f.Line)
			}
			if loc == "" {
				// Repository-wide finding (e.g. a toolchain failure):
				// no location to show, only the category.
				fmt.Fprintf(b, "- `[%s]` %s\n", f.Category, f.Message)
			} else {
				fmt.Fprintf(b, "- **%s** `[%s]` %s\n", loc, f.Category, f.Message)
			}
			if f.Suggestion != "" {
				fmt.Fprintf(b, "  - Suggestion: %s\n", f.Suggestion)
			}
		}
	}
}

// writeContext makes the limits of the LLM context explicit.
func writeContext(b *strings.Builder, r *Report) {
	if len(r.Truncated) > 0 {
		b.WriteString("\n## Context truncated by budget\n\nOnly the beginning of these files fits the LLM context:\n\n")
		for _, path := range r.Truncated {
			fmt.Fprintf(b, "- **%s**\n", path)
		}
	}
	writeCut(b, r.Cut)
}

// writeCut lists the relevant files the context budget excluded, so
// what the model could not see is explicit rather than silent.
func writeCut(b *strings.Builder, cut []CutFile) {
	if len(cut) == 0 {
		return
	}
	fmt.Fprintf(b, "\n## Context cut by budget\n\n")
	fmt.Fprintf(b, "%d relevant file(s) ranked for the LLM context but did not fit the budget and are left out of the LLM context:\n\n", len(cut))
	for i, f := range cut {
		if i >= 20 {
			fmt.Fprintf(b, "- … and %d more\n", len(cut)-20)
			break
		}
		fmt.Fprintf(b, "- **%s** (score %d, %s)\n", f.Path, f.Score, f.Reason)
	}
}

func filterBySeverity(findings []Finding, sev Severity) []Finding {
	var out []Finding
	for _, f := range findings {
		if f.Severity == sev {
			out = append(out, f)
		}
	}
	return out
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
