// Command argus is an autonomous code review agent.
//
// Usage:
//
//	argus review <path-to-repo> [--provider ollama|gemini] [--model <name>] [--out report.md] [--no-llm]
//	argus graph <path-to-repo> [--format text|json|dot]
//	argus impact <path-to-repo> <symbol> [--depth 3] [--format text|json]
//
// Argus itself never writes to the reviewed repository. By default it
// only runs `go vet`; --run-tests also runs `go test`, which executes
// the repository's code and can do anything your user can. The only network access is the configured LLM
// provider, and detected secrets are masked before anything is sent
// to it.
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

	"github.com/DannyahIA/argus/internal/graph"
	"github.com/DannyahIA/argus/internal/llm"
	"github.com/DannyahIA/argus/internal/review"
	"github.com/DannyahIA/argus/internal/scan"
	"github.com/DannyahIA/argus/internal/secrets"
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
	case "graph":
		runGraph(os.Args[2:])
	case "impact":
		runImpact(os.Args[2:])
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
  argus graph <path-to-repo> [flags]
  argus impact <path-to-repo> <symbol> [flags]

Review flags:
  --provider ollama|gemini   LLM provider (default "ollama")
  --model <name>             model name (default: qwen2.5-coder:7b for ollama, gemini-2.0-flash for gemini)
  --out <file>               also write the Markdown report to this file
  --no-llm                   static checks only, no LLM call
  --run-tests                also run go test (executes repository code)
  --no-secrets               skip the hardcoded-secret scan and masking
  --context-tokens <n>       LLM context budget in estimated tokens (default 3000)
  --context-files <n>        max files sent to the LLM (default 5)
  --no-graph                 do not build the dependency graph

Graph flags:
  --format text|json|dot     output format (default "text")
  --seeds <a.go,b.go>        files to rank the selection around
  --context-tokens <n>       context budget for the selection preview
  --context-files <n>        max files in the selection preview
  --out <file>               also write the graph output to this file

Impact flags:
  --depth <n>                transitive dependent depth (default 3)
  --format text|json         output format (default "text")

Examples:
  argus review ./my-project
  argus review ./my-project --provider gemini --out review.md
  argus review ./my-project --no-llm
  argus graph ./my-project
  argus impact ./my-project Store.Get

Environment:
  OLLAMA_HOST     Ollama base URL (default http://localhost:11434)
  GEMINI_API_KEY  API key for --provider gemini

Exit code is 1 on critical static findings (LLM findings are advisory),
2 on usage errors, 0 otherwise.
`)
}

func runReview(args []string) {
	target, outPath, opts := parseReviewArgs(args)
	abs, err := resolveRoot(target)
	if err != nil {
		fatal(err)
	}

	report := runPhases(abs, target, opts)
	rendered := review.RenderMarkdown(report)
	fmt.Println(rendered)

	if outPath != "" {
		if err := writeReport(outPath, rendered); err != nil {
			fatal(err)
		}
		fmt.Fprintf(os.Stderr, "report written to %s\n", outPath)
	}
	if report.HasCritical() {
		os.Exit(1)
	}
}

// parseReviewArgs parses `argus review` flags, which may appear
// before or after the repository path (see splitArgs).
func parseReviewArgs(args []string) (target, outPath string, opts reviewOptions) {
	fs := flag.NewFlagSet("review", flag.ExitOnError)
	providerName := fs.String("provider", "ollama", "LLM provider: ollama or gemini")
	model := fs.String("model", "", "model name (defaults per provider)")
	out := fs.String("out", "", "also write the Markdown report to this file")
	noLLM := fs.Bool("no-llm", false, "skip the LLM step, static checks only")
	noSecrets := fs.Bool("no-secrets", false, "skip the hardcoded-secret scan and masking")
	contextTokens := fs.Int("context-tokens", graph.DefaultBudget().MaxTokens, "LLM context budget in estimated tokens")
	contextFiles := fs.Int("context-files", graph.DefaultBudget().MaxFiles, "max files sent to the LLM")
	runTests := fs.Bool("run-tests", false, "run go test: EXECUTES code from the reviewed repository")
	noGraph := fs.Bool("no-graph", false, "do not build the dependency graph")

	flagArgs, positionals := splitArgs(args, map[string]bool{
		"provider": true, "model": true, "out": true,
		"context-tokens": true, "context-files": true,
	})
	if err := fs.Parse(flagArgs); err != nil {
		os.Exit(2)
	}
	if len(positionals) != 1 {
		fmt.Fprintln(os.Stderr, "review requires exactly one repository path")
		fs.Usage()
		os.Exit(2)
	}
	if err := validProvider(*providerName); err != nil && !*noLLM {
		fatal(err)
	}
	return positionals[0], *out, reviewOptions{
		runTests:     *runTests,
		providerName: *providerName,
		model:        *model,
		noLLM:        *noLLM,
		noGraph:      *noGraph,
		noSecrets:    *noSecrets,
		budget: graph.Budget{
			MaxTokens:       *contextTokens,
			MaxFiles:        *contextFiles,
			MaxCharsPerFile: maxExcerptChars,
		},
	}
}

type reviewOptions struct {
	providerName string
	model        string
	noLLM        bool
	noGraph      bool
	noSecrets    bool
	runTests     bool
	budget       graph.Budget
}

// runPhases executes the review pipeline: static checks, Go toolchain
// checks, dependency graph, then the optional LLM pass. It returns
// the finished report.
func runPhases(abs, target string, opts reviewOptions) *review.Report {
	// 1. Collect files.
	files, skipped, err := scan.Collect(abs)
	if err != nil {
		fatal(fmt.Errorf("cannot review %s: %w", target, err))
	}

	// 2. Deterministic static checks.
	findings := scan.RunStaticChecks(abs, files)

	ctx := context.Background()
	findings, redact := checkPhase(ctx, abs, findings, opts)

	report := &review.Report{
		Target:       target,
		GeneratedAt:  time.Now().UTC(),
		FilesScanned: len(files),
		FilesSkipped: skipped,
	}

	// 4. Dependency graph (Go only): ranks the LLM context and adds
	// a one-line summary to the report. Failure degrades to v1
	// behaviour, never blocks the review.
	var g *graph.Graph
	var sel graph.Selection
	if !opts.noGraph {
		g, sel, findings = graphPhase(abs, findings, opts, report)
	}

	// 5. LLM pass, unless disabled.
	if opts.noLLM {
		report.Provider = "static-only"
	} else {
		findings = runLLMPhase(ctx, abs, files, findings, opts, g, sel, report)
	}

	// Single choke point: nothing reaches the report unredacted.
	redactFindings(findings, redact)
	report.LLMNote = redact(report.LLMNote)
	review.SortFindings(findings)
	report.Findings = findings
	return report
}

// graphPhase builds the dependency graph, records its summary and
// import-cycle findings, and selects the LLM context. Selection runs
// even for static-only reviews so the report can list what the
// budget would cut. A failed build degrades to no graph.
func graphPhase(abs string, findings []review.Finding, opts reviewOptions, report *review.Report) (*graph.Graph, graph.Selection, []review.Finding) {
	built, err := graph.Build(abs)
	if err != nil || len(built.Nodes) == 0 {
		return nil, graph.Selection{}, findings
	}
	report.Graph = built.Summary()
	// Deterministic graph rules are the review: cycles, coupling,
	// hubs, unused exports — each with evidence, no LLM involved.
	findings = append(findings, built.Findings()...)
	sel := built.Select(seedWeights(findings), opts.budget)
	for _, f := range sel.Files {
		if int64(f.Chars) < built.FileSize(f.Path) {
			report.Truncated = append(report.Truncated, f.Path)
		}
	}
	for _, cut := range sel.Cut {
		report.Cut = append(report.Cut, review.CutFile{
			Path: cut.Path, Score: cut.Score, Reason: cut.Reason,
		})
	}
	return built, sel, findings
}

// runLLMPhase runs the LLM review step. On any failure it degrades
// gracefully to a static-only report, recording the reason in the
// report and on stderr — the review still completes instead of dying
// because a local model is not running.
func runLLMPhase(ctx context.Context, abs string, files []scan.File, findings []review.Finding, opts reviewOptions, g *graph.Graph, sel graph.Selection, report *review.Report) []review.Finding {
	provider, err := buildProvider(opts.providerName, opts.model)
	if err != nil {
		return staticOnly(report, findings, err)
	}
	report.Provider = provider.Name()
	llmCtx, cancel := context.WithTimeout(ctx, llmTimeout)
	defer cancel()
	// v4: Argus is the reviewer, the LLM only narrates. The model
	// receives the structured findings and the graph summary —
	// never source excerpts — and its text is validated against
	// the findings before it reaches the report.
	complete, ok := provider.(interface {
		Complete(context.Context, string) (string, error)
	})
	if !ok {
		return staticOnly(report, findings, fmt.Errorf("provider %s cannot narrate", provider.Name()))
	}
	summary := report.Graph
	if g != nil {
		summary = g.ContextSummary(sel)
	}
	narrative, err := llm.NewNarrator(complete.Complete).Narrate(llmCtx, findings, summary)
	if err != nil {
		return staticOnly(report, findings, err)
	}
	report.Narrative = narrative
	return findings
}

// staticOnly marks the report as static-only with the reason, warns
// on stderr, and returns the findings unchanged.
func staticOnly(report *review.Report, findings []review.Finding, err error) []review.Finding {
	report.Provider = "static-only"
	report.LLMNote = "LLM review skipped: " + err.Error()
	fmt.Fprintln(os.Stderr, "warning: "+secrets.Mask(report.LLMNote))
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

func validProvider(name string) error {
	switch strings.ToLower(name) {
	case "ollama", "gemini":
		return nil
	}
	return fmt.Errorf("unknown provider %q (use ollama or gemini)", name)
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

// seedWeights maps files with findings to selection weights,
// weighted by severity.
func seedWeights(findings []review.Finding) map[string]int {
	seeds := map[string]int{}
	for _, f := range findings {
		switch f.Severity {
		case review.SeverityCritical:
			seeds[f.File] += 3
		case review.SeverityWarning:
			seeds[f.File] += 2
		default:
			seeds[f.File]++
		}
	}
	return seeds
}

// buildExcerpts picks the files most worth showing to the model.
// With a dependency graph it uses the ranked, budget-bounded
// selection; without one (non-Go repo, --no-graph, build failure) it
// falls back to the v1 heuristic: files with findings first, then
// the largest files. Unless --no-secrets was given, detected secret
// values are masked in every excerpt before it leaves the machine.
func buildExcerpts(files []scan.File, findings []review.Finding, g *graph.Graph, sel graph.Selection, noSecrets bool) ([]llm.Excerpt, string) {
	mask := func(text string) string {
		if noSecrets {
			return text
		}
		return secrets.Mask(text)
	}
	if g != nil {
		if excerpts, summary, ok := graphExcerpts(files, g, sel, mask); ok {
			return excerpts, summary
		}
	}
	return heuristicExcerpts(files, findings, mask), ""
}

// graphExcerpts materialises the graph selection as excerpts.
func graphExcerpts(files []scan.File, g *graph.Graph, sel graph.Selection, mask func(string) string) ([]llm.Excerpt, string, bool) {
	if len(sel.Files) == 0 {
		return nil, "", false
	}
	byRel := map[string]scan.File{}
	for _, f := range files {
		byRel[f.Rel] = f
	}
	var excerpts []llm.Excerpt
	for _, selected := range sel.Files {
		f, ok := byRel[selected.Path]
		if !ok {
			continue
		}
		content, err := os.ReadFile(f.Path)
		if err != nil {
			continue
		}
		text := mask(string(content))
		if len(text) > selected.Chars {
			text = text[:selected.Chars] + "\n… (truncated)"
		}
		excerpts = append(excerpts, llm.Excerpt{Path: f.Rel, Content: text})
	}
	if len(excerpts) == 0 {
		return nil, "", false
	}
	return excerpts, g.ContextSummary(sel), true
}

// heuristicExcerpts is the v1 selection: files with static findings
// first (most findings first), then the largest remaining files,
// all truncated to a bounded total.
func heuristicExcerpts(files []scan.File, findings []review.Finding, mask func(string) string) []llm.Excerpt {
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
		text := mask(string(content))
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

// resolveRoot returns the absolute, symlink-free repository root.
// The collectors never follow links, so a linked root would
// otherwise be reviewed as an empty, clean repository.
func resolveRoot(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}
