package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/DannyahIA/argus/internal/graph"
)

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
	abs, err := resolveRoot(positionals[0])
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

// runImpact implements `argus impact`: the blast radius of changing
// one symbol — direct and transitive dependents, plus what the
// symbol itself depends on.
func runImpact(args []string) {
	fs := flag.NewFlagSet("impact", flag.ExitOnError)
	format := fs.String("format", "text", "output format: text or json")
	depth := fs.Int("depth", 3, "transitive dependent depth")
	flagArgs, positionals := splitArgs(args, map[string]bool{
		"format": true, "depth": true,
	})
	if err := fs.Parse(flagArgs); err != nil {
		os.Exit(2)
	}
	if len(positionals) != 2 {
		fmt.Fprintln(os.Stderr, "impact requires a repository path and a symbol name")
		fs.Usage()
		os.Exit(2)
	}
	abs, err := resolveRoot(positionals[0])
	if err != nil {
		fatal(err)
	}
	g, err := graph.Build(abs)
	if err != nil {
		fatal(fmt.Errorf("cannot build graph for %s: %w", positionals[0], err))
	}
	imp, candidates, err := g.ImpactOf(positionals[1], *depth)
	if err != nil {
		fmt.Fprintf(os.Stderr, "argus: %v\n", err)
		if len(candidates) > 0 {
			fmt.Fprintln(os.Stderr, "did you mean:")
			for _, c := range candidates {
				fmt.Fprintf(os.Stderr, "  %s (%s, %s:%d)\n", c.Name, c.Package, c.File, c.Line)
			}
		}
		os.Exit(2)
	}
	switch strings.ToLower(*format) {
	case "text":
		fmt.Print(graph.RenderImpactText(imp))
	case "json":
		data, err := json.MarshalIndent(imp, "", "  ")
		if err != nil {
			fatal(err)
		}
		fmt.Println(string(data))
	default:
		fatal(fmt.Errorf("unknown format %q (use text or json)", *format))
	}
}
