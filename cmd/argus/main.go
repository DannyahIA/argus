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

	"github.com/DannyahIA/argus/internal/graph"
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
	case "graph":
		runGraph(os.Args[2:])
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
	target, outPath, opts := parseReviewArgs(args)
	abs, err := filepath.Abs(target)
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
	contextTokens := fs.Int("context-tokens", graph.DefaultBudget().MaxTokens, "LLM context budget in estimated tokens")
	contextFiles := fs.Int("context-files", graph.DefaultBudget().MaxFiles, "max files sent to the LLM")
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
	return positionals[0], *out, reviewOptions{
		providerName: *providerName,
		model:        *model,
		noLLM:        *noLLM,
		noGraph:      *noGraph,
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

	// 4. Dependency graph (Go only): ranks the LLM context and adds
	// a one-line summary to the report. Failure degrades to v1
	// behaviour, never blocks the review.
	var g *graph.Graph
	if !opts.noGraph {
		if built, err := graph.Build(abs); err == nil && len(built.Nodes) > 0 {
			g = built
			report.Graph = g.Summary()
		}
	}

	// 5. LLM pass, unless disabled.
	if opts.noLLM {
		report.Provider = "static-only"
	} else {
		findings = runLLMPhase(ctx, abs, files, findings, opts, g, report)
	}

	review.SortFindings(findings)
	report.Findings = findings
	return report
}

// runLLMPhase runs the LLM review step. On any failure it degrades
// gracefully to a static-only report, recording the reason in the
// report and on stderr — the review still completes instead of dying
// because a local model is not running.
func runLLMPhase(ctx context.Context, abs string, files []scan.File, findings []review.Finding, opts reviewOptions, g *graph.Graph, report *review.Report) []review.Finding {
	provider, err := buildProvider(opts.providerName, opts.model)
	if err != nil {
		return staticOnly(report, findings, err)
	}
	report.Provider = provider.Name()
	llmCtx, cancel := context.WithTimeout(ctx, llmTimeout)
	defer cancel()
	excerpts, graphContext := buildExcerpts(abs, files, findings, g, opts.budget)
	llmFindings, err := provider.Review(llmCtx, llm.ReviewRequest{
		Target:         abs,
		StaticFindings: findings,
		Excerpts:       excerpts,
		Context:        graphContext,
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

// buildExcerpts picks the files most worth showing to the model.
// With a dependency graph, files with static findings seed a ranked
// selection of their neighbours within the token budget, and a
// compact graph summary accompanies the excerpts. Without a graph
// (non-Go repo, --no-graph, build failure) it falls back to the v1
// heuristic: files with findings first, then the largest files.
func buildExcerpts(root string, files []scan.File, findings []review.Finding, g *graph.Graph, budget graph.Budget) ([]llm.Excerpt, string) {
	if g != nil {
		if excerpts, summary, ok := graphExcerpts(root, files, findings, g, budget); ok {
			return excerpts, summary
		}
	}
	return heuristicExcerpts(files, findings), ""
}

// graphExcerpts selects context from the graph. Seeds are the files
// with static findings, weighted by severity.
func graphExcerpts(root string, files []scan.File, findings []review.Finding, g *graph.Graph, budget graph.Budget) ([]llm.Excerpt, string, bool) {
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
	sel := g.Select(seeds, budget)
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
		text := string(content)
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
func heuristicExcerpts(files []scan.File, findings []review.Finding) []llm.Excerpt {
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

// runGraph implements `argus graph`: build the dependency graph and
// print it as text (default), JSON or Graphviz DOT, including the
// context selection a review would send to the LLM.
func runGraph(args []string) {
	fs := flag.NewFlagSet("graph", flag.ExitOnError)
	format := fs.String("format", "text", "output format: text, json or dot")
	contextTokens := fs.Int("context-tokens", graph.DefaultBudget().MaxTokens, "context budget in estimated tokens")
	contextFiles := fs.Int("context-files", graph.DefaultBudget().MaxFiles, "max files in the selection preview")
	seedsFlag := fs.String("seeds", "", "comma-separated files to rank the selection around")
	outPath := fs.String("out", "", "also write the graph output to this file")
	flagArgs, positionals := splitArgs(args, map[string]bool{
		"format": true, "context-tokens": true, "context-files": true,
		"seeds": true, "out": true,
	})
	if err := fs.Parse(flagArgs); err != nil {
		os.Exit(2)
	}
	if len(positionals) != 1 {
		fmt.Fprintln(os.Stderr, "graph requires exactly one repository path")
		fs.Usage()
		os.Exit(2)
	}
	abs, err := filepath.Abs(positionals[0])
	if err != nil {
		fatal(err)
	}
	g, err := graph.Build(abs)
	if err != nil {
		fatal(fmt.Errorf("cannot build graph for %s: %w", positionals[0], err))
	}
	seeds := map[string]int{}
	for _, seed := range strings.Split(*seedsFlag, ",") {
		if seed = strings.TrimSpace(seed); seed != "" {
			seeds[filepath.ToSlash(seed)] = 1
		}
	}
	sel := g.Select(seeds, graph.Budget{
		MaxTokens:       *contextTokens,
		MaxFiles:        *contextFiles,
		MaxCharsPerFile: maxExcerptChars,
	})
	rendered, err := renderGraph(g, sel, *format)
	if err != nil {
		fatal(err)
	}
	fmt.Print(rendered)
	if *outPath != "" {
		if err := writeReport(*outPath, rendered); err != nil {
			fatal(err)
		}
		fmt.Fprintf(os.Stderr, "graph written to %s\n", *outPath)
	}
}

func renderGraph(g *graph.Graph, sel graph.Selection, format string) (string, error) {
	switch strings.ToLower(format) {
	case "text":
		return graph.RenderText(g, sel), nil
	case "json":
		return graph.RenderJSON(g, sel)
	case "dot":
		return graph.RenderDOT(g), nil
	default:
		return "", fmt.Errorf("unknown format %q (use text, json or dot)", format)
	}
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
