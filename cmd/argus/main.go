// Command argus is an autonomous code review agent.
//
// Usage:
//
//	argus review <path-to-repo> [--provider ollama|gemini] [--model <name>] [--out report.md] [--no-llm]
//
// It is read-only by design: it never modifies the reviewed repository.
// The only commands it runs are `go vet` and `go test`, which do not
// change source files. The only network access is the configured LLM
// provider.
//
// Exit code is 0 when no critical findings exist, 1 otherwise, so the
// tool can gate a CI pipeline. Use --out to save the Markdown report.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/DannyahIA/argus/internal/llm"
	"github.com/DannyahIA/argus/internal/review"
	"github.com/DannyahIA/argus/internal/scan"
)

// Limits for what is sent to the LLM. The model gets context, not the
// whole repository: files with static findings first, truncated.
const (
	maxExcerptFiles  = 5
	maxExcerptChars  = 3000
	maxTotalLLMChars = 12000
	llmTimeout       = 180 * time.Second
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "review":
		runReview(os.Args[2:])
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `Argus — autonomous code review agent.

Usage:
  argus review <path-to-repo> [flags]

Flags:
  --provider ollama|gemini   LLM provider (default "ollama")
  --model <name>             model name (default: qwen2.5-coder:7b for ollama, gemini-2.0-flash for gemini)
  --out <file>               also write the Markdown report to this file
  --no-llm                   static checks only, no LLM call

Examples:
  argus review ./my-project
  argus review ./my-project --provider gemini --out review.md
  argus review ./my-project --no-llm

Environment:
  OLLAMA_HOST     Ollama base URL (default http://localhost:11434)
  GEMINI_API_KEY  API key for --provider gemini

Exit code is 0 when no critical findings exist, 1 otherwise.
`)
}

func runReview(args []string) {
	fs := flag.NewFlagSet("review", flag.ExitOnError)
	providerName := fs.String("provider", "ollama", "LLM provider: ollama or gemini")
	model := fs.String("model", "", "model name (defaults per provider)")
	outPath := fs.String("out", "", "also write the Markdown report to this file")
	noLLM := fs.Bool("no-llm", false, "skip the LLM step, static checks only")

	// Go's flag package stops parsing at the first positional argument,
	// so `review . --no-llm` would silently drop the flags. Split the
	// arguments ourselves so flags work in any position.
	flagArgs, positionals := splitArgs(args, map[string]bool{
		"provider": true, "model": true, "out": true,
	})
	if err := fs.Parse(flagArgs); err != nil {
		os.Exit(2)
	}
	if len(positionals) != 1 {
		fmt.Fprintln(os.Stderr, "review requires exactly one repository path")
		fs.Usage()
		os.Exit(2)
	}

	target := positionals[0]
	abs, err := filepath.Abs(target)
	if err != nil {
		fatal(err)
	}

	report := runPhases(abs, target, *providerName, *model, *noLLM)

	rendered := review.RenderMarkdown(report)
	fmt.Println(rendered)

	if *outPath != "" {
		if err := writeReport(*outPath, rendered); err != nil {
			fatal(err)
		}
		fmt.Fprintf(os.Stderr, "report written to %s\n", *outPath)
	}

	if report.HasCritical() {
		os.Exit(1)
	}
}

// runPhases executes the review pipeline: static checks, Go toolchain
// checks, then the optional LLM pass. It returns the finished report.
func runPhases(abs, target, providerName, model string, noLLM bool) *review.Report {
	// 1. Collect files.
	files, skipped, err := scan.Collect(abs)
	if err != nil {
		fatal(fmt.Errorf("cannot review %s: %w", target, err))
	}

	// 2. Deterministic static checks.
	findings := scan.RunStaticChecks(abs, files)

	// 3. Go toolchain checks (read-only) when applicable.
	ctx := context.Background()
	if scan.IsGoProject(abs) {
		findings = append(findings, scan.RunGoVet(ctx, abs)...)
		findings = append(findings, scan.RunGoTest(ctx, abs)...)
	}

	report := &review.Report{
		Target:       target,
		GeneratedAt:  time.Now().UTC(),
		FilesScanned: len(files),
		FilesSkipped: skipped,
	}

	// 4. LLM pass, unless disabled.
	if noLLM {
		report.Provider = "static-only"
	} else {
		findings = runLLMPhase(ctx, abs, files, findings, providerName, model, report)
	}

	review.SortFindings(findings)
	report.Findings = findings
	return report
}

// runLLMPhase runs the LLM review step. On any failure it degrades
// gracefully to a static-only report, recording the reason in the
// report and on stderr — the review still completes instead of dying
// because a local model is not running.
func runLLMPhase(ctx context.Context, abs string, files []scan.File, findings []review.Finding, providerName, model string, report *review.Report) []review.Finding {
	provider, err := buildProvider(providerName, model)
	if err != nil {
		return staticOnly(report, findings, err)
	}
	report.Provider = provider.Name()
	llmCtx, cancel := context.WithTimeout(ctx, llmTimeout)
	defer cancel()
	llmFindings, err := provider.Review(llmCtx, llm.ReviewRequest{
		Target:         abs,
		StaticFindings: findings,
		Excerpts:       buildExcerpts(abs, files, findings),
	})
	if err != nil {
		return staticOnly(report, findings, err)
	}
	return append(findings, llmFindings...)
}

// staticOnly marks the report as static-only with the reason, warns
// on stderr, and returns the findings unchanged.
func staticOnly(report *review.Report, findings []review.Finding, err error) []review.Finding {
	report.Provider = "static-only"
	report.LLMNote = "LLM review skipped: " + err.Error()
	fmt.Fprintln(os.Stderr, "warning: "+report.LLMNote)
	return findings
}

// writeReport writes the rendered report, creating parent
// directories when needed.
func writeReport(path, rendered string) error {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("cannot create directory for %s: %w", path, err)
		}
	}
	if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
		return fmt.Errorf("cannot write report to %s: %w", path, err)
	}
	return nil
}

func buildProvider(name, model string) (llm.Provider, error) {
	switch strings.ToLower(name) {
	case "ollama":
		if model == "" {
			model = llm.DefaultOllamaModel
		}
		return llm.NewOllama(model), nil
	case "gemini":
		if model == "" {
			model = llm.DefaultGeminiModel
		}
		return llm.NewGemini(model)
	default:
		return nil, fmt.Errorf("unknown provider %q (use ollama or gemini)", name)
	}
}

// buildExcerpts picks the files most worth showing to the model:
// files with static findings first (most findings first), then the
// largest remaining files, all truncated. Total size is bounded so the
// prompt stays small and cheap.
func buildExcerpts(root string, files []scan.File, findings []review.Finding) []llm.Excerpt {
	counts := map[string]int{}
	for _, f := range findings {
		counts[f.File]++
	}
	ordered := make([]scan.File, len(files))
	copy(ordered, files)
	sort.SliceStable(ordered, func(i, j int) bool {
		ci, cj := counts[ordered[i].Rel], counts[ordered[j].Rel]
		if ci != cj {
			return ci > cj
		}
		return ordered[i].Size > ordered[j].Size
	})

	var excerpts []llm.Excerpt
	total := 0
	for _, f := range ordered {
		if len(excerpts) >= maxExcerptFiles || total >= maxTotalLLMChars {
			break
		}
		content, err := os.ReadFile(f.Path)
		if err != nil {
			continue
		}
		text := string(content)
		if len(text) > maxExcerptChars {
			text = text[:maxExcerptChars] + "\n… (truncated)"
		}
		total += len(text)
		excerpts = append(excerpts, llm.Excerpt{Path: f.Rel, Content: text})
	}
	return excerpts
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "argus: "+err.Error())
	os.Exit(2)
}

// splitArgs separates flag tokens from positional arguments, so flags
// may appear before or after the repository path. valueFlags names
// the flags that consume the following token as their value
// (e.g. --out report.md); --flag=value tokens are always flags.
func splitArgs(args []string, valueFlags map[string]bool) (flagArgs, positionals []string) {
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			positionals = append(positionals, tok)
			continue
		}
		flagArgs = append(flagArgs, tok)
		name := strings.TrimLeft(tok, "-")
		if idx := strings.Index(name, "="); idx >= 0 {
			name = name[:idx]
		}
		if valueFlags[name] && !strings.Contains(tok, "=") && i+1 < len(args) {
			i++
			flagArgs = append(flagArgs, args[i])
		}
	}
	return flagArgs, positionals
}
