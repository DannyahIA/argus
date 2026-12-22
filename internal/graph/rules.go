package graph

import (
	"fmt"
	"math"
	"path"
	"sort"
	"strings"

	"github.com/DannyahIA/argus/internal/review"
)

// Deterministic review rules over the dependency graph.
//
// Argus is the reviewer: these rules produce the findings, with the
// numeric evidence that justifies each one, and the LLM (if any) only
// narrates them. Every rule therefore has to be conservative — a
// finding a senior reviewer would not sign is worse than a missed
// one — so thresholds are set to flag clear outliers, not averages,
// and each rule documents what it deliberately does not flag.
//
// All rules read only the exported Nodes/Edges slices. They never
// touch the builder's internal index, so they work identically on a
// graph built by Build and on a synthetic graph assembled in a test
// (or deserialized from JSON).
const (
	// highCouplingMinFanOut is the smallest number of distinct local
	// packages a package may import before coupling is even
	// considered. Below this, importing many packages is ordinary Go
	// composition (a cmd package wiring eight small packages is
	// healthy, not coupled), whatever the median says.
	highCouplingMinFanOut = 8

	// highCouplingMedianFactor additionally requires the fan-out to
	// be at least this many times the median local package's
	// fan-out. A uniformly dense codebase (every package imports
	// ~8 others) has a design property, not one coupled outlier,
	// and flagging all of it would be noise.
	highCouplingMedianFactor = 3

	// hubFileMinFiles is the smallest file population for which a
	// median degree means anything. In a 3-file repo every file is
	// "above median" by construction.
	hubFileMinFiles = 5

	// hubFileMinDegree is the smallest weighted degree (call,
	// reference and import edges touching the file or the symbols
	// it defines) a file needs before it can be a hub. Twenty
	// weighted connections is a file much of the codebase routes
	// through; below that, centrality is normal structure.
	hubFileMinDegree = 20

	// hubFileMedianFactor requires the degree to also be at least
	// this many times the median file's degree, so only clear
	// outliers flag — a repo where every file is equally connected
	// has no hub file.
	hubFileMedianFactor = 4
)

// Findings runs the deterministic graph rules and returns their
// findings, ordered deterministically (severity, then file, line,
// category, message) regardless of node/edge order in the graph.
//
// The rules are:
//
//   - import-cycle (warning): local packages importing each other in
//     a cycle. Go forbids this at compile time, so the tree does not
//     build as-is. The external test pattern (package foo_test
//     importing foo) is not a cycle and is excluded.
//   - high-coupling (warning): a package whose local import fan-out
//     is a clear outlier (see the threshold constants above).
//   - hub-file (info): a file whose weighted degree is a clear
//     outlier versus the median file. Info, not warning: centrality
//     alone is a risk to know about, not a proven defect.
//   - unused-export (info, heuristic): an exported symbol with no
//     incoming call/reference edges, but only where that is
//     actually evidence of dead code — main packages (which cannot
//     be imported) and internal/ packages (which only this tree may
//     import). An unused export of an ordinary library package is
//     usually its public API, so it is never flagged. Methods are
//     ignored (interface satisfaction is implicit and invisible to
//     this graph) and so is main. The rule is suppressed entirely
//     when the graph has parse errors, because a file that did not
//     parse may hold the missing reference.
func (g *Graph) Findings() []review.Finding {
	if g == nil || len(g.Nodes) == 0 {
		return nil
	}
	ix := newRuleIndex(g)
	var findings []review.Finding
	findings = append(findings, ix.importCycleFindings()...)
	findings = append(findings, ix.highCouplingFindings()...)
	findings = append(findings, ix.hubFileFindings()...)
	findings = append(findings, ix.unusedExportFindings(g.ParseErrors)...)
	sort.Slice(findings, func(i, j int) bool {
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
		if a.Category != b.Category {
			return a.Category < b.Category
		}
		return a.Message < b.Message
	})
	return findings
}

// ruleIndex is the rules' own view of the graph, derived purely from
// the exported Nodes/Edges. It exists so no rule depends on the
// builder's internal index (nil on synthetic graphs).
type ruleIndex struct {
	byID map[string]Node
	// localPkgs maps a local package import path to its package
	// node. External test packages (foo_test) are excluded: they
	// share foo's import path but are not importable packages.
	localPkgs map[string]Node
	// imports maps a local package path to the sorted set of local
	// package paths it imports (self-imports excluded; see self).
	imports map[string][]string
	// self records local packages that import themselves.
	self map[string]bool
	// filesByPkg maps a package path to its non-test files, sorted
	// by path, for picking a finding's location.
	filesByPkg map[string][]Node
	// importFile maps "fromPkg\x00toPkg" to the smallest file in
	// fromPkg that imports toPkg, when a file-level edge records it.
	importFile map[string]string
	edges      []Edge
	nodes      []Node
}

func newRuleIndex(g *Graph) *ruleIndex {
	ix := &ruleIndex{
		byID:       map[string]Node{},
		localPkgs:  map[string]Node{},
		imports:    map[string][]string{},
		self:       map[string]bool{},
		filesByPkg: map[string][]Node{},
		importFile: map[string]string{},
		edges:      g.Edges,
		nodes:      g.Nodes,
	}
	for _, n := range g.Nodes {
		ix.byID[n.ID] = n
	}
	for _, n := range g.Nodes {
		switch n.Kind {
		case KindPackage:
			if n.External || n.Package == "" || strings.HasSuffix(n.Name, "_test") {
				continue
			}
			// One node per import path; keep the smallest ID so
			// the choice is deterministic on duplicate nodes.
			if cur, ok := ix.localPkgs[n.Package]; !ok || n.ID < cur.ID {
				ix.localPkgs[n.Package] = n
			}
		case KindFile:
			if !n.Test && n.Package != "" {
				ix.filesByPkg[n.Package] = append(ix.filesByPkg[n.Package], n)
			}
		}
	}
	for pkg := range ix.filesByPkg {
		files := ix.filesByPkg[pkg]
		sort.Slice(files, func(i, j int) bool { return filePath(files[i]) < filePath(files[j]) })
		ix.filesByPkg[pkg] = files
	}

	// Import adjacency from both package->package and file->package
	// edges, deduplicated. The builder emits both (except from
	// external test packages, whose package edge is deliberately
	// omitted); accepting either keeps the rules correct on graphs
	// that carry only one of them. Test sources never contribute:
	// foo_test importing foo, or a helper foo_test uses, is not a
	// cycle and not coupling of the package under test.
	seen := map[string]map[string]bool{}
	for _, e := range g.Edges {
		if e.Kind != EdgeImports {
			continue
		}
		from, okFrom := ix.byID[e.From]
		to, okTo := ix.byID[e.To]
		if !okFrom || !okTo || to.Kind != KindPackage || to.External || to.Package == "" {
			continue
		}
		var src string
		switch from.Kind {
		case KindPackage:
			if from.External || strings.HasSuffix(from.Name, "_test") {
				continue
			}
			src = from.Package
		case KindFile:
			if from.Test {
				continue
			}
			src = from.Package
			if src != "" && src != to.Package {
				key := src + "\x00" + to.Package
				if cur, ok := ix.importFile[key]; !ok || filePath(from) < cur {
					ix.importFile[key] = filePath(from)
				}
			}
		default:
			continue
		}
		if src == "" {
			continue
		}
		if src == to.Package {
			ix.self[src] = true
			continue
		}
		if seen[src] == nil {
			seen[src] = map[string]bool{}
		}
		if !seen[src][to.Package] {
			seen[src][to.Package] = true
			ix.imports[src] = append(ix.imports[src], to.Package)
		}
	}
	for src := range ix.imports {
		sort.Strings(ix.imports[src])
	}
	return ix
}

func filePath(n Node) string {
	if n.File != "" {
		return n.File
	}
	return n.Name
}

// locationFor returns a representative file for a package: the file
// that imports nextPkg if one is recorded, else the package's first
// file. Line is always 0 — the graph does not record import lines,
// and inventing one would be worse than a whole-file location.
func (ix *ruleIndex) locationFor(pkg, nextPkg string) string {
	if f, ok := ix.importFile[pkg+"\x00"+nextPkg]; ok {
		return f
	}
	if files := ix.filesByPkg[pkg]; len(files) > 0 {
		return filePath(files[0])
	}
	return ""
}

// importCycleFindings detects cycles with its own adjacency (built
// above from Nodes/Edges), not Graph.ImportCycles, which resolves
// nodes through the builder's internal index and therefore sees
// nothing on a synthetic graph.
func (ix *ruleIndex) importCycleFindings() []review.Finding {
	adj := map[string][]string{}
	for pkg := range ix.localPkgs {
		adj[pkg] = ix.imports[pkg]
	}
	// A package that only appears as an import source (no package
	// node of its own) still participates in cycles.
	for src, targets := range ix.imports {
		if _, ok := adj[src]; !ok {
			adj[src] = targets
		}
	}
	t := &tarjan{adj: adj, index: map[string]int{}, low: map[string]int{}, onStack: map[string]bool{}}
	var pkgs []string
	for p := range adj {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	for _, p := range pkgs {
		if _, visited := t.index[p]; !visited {
			t.strongConnect(p)
		}
	}

	var findings []review.Finding
	for _, comp := range t.components {
		switch {
		case len(comp) > 1:
			cycle := concreteCycle(comp, adj)
			if cycle == nil {
				continue // cannot happen inside an SCC; never guess
			}
			consequence := "Go forbids import cycles, so this tree does not build as-is"
			for _, p := range comp {
				if ix.localPkgs[p].Language == "typescript" {
					consequence = "TypeScript allows import cycles, but they make module initialization order fragile and can surface as undefined imports at runtime"
					break
				}
			}
			findings = append(findings, review.Finding{
				Severity: review.SeverityWarning,
				File:     ix.locationFor(cycle[0], cycle[1]),
				Category: "import-cycle",
				Message: fmt.Sprintf("import cycle across %d local packages: %s; %s",
					len(comp), strings.Join(append(append([]string{}, cycle...), cycle[0]), " -> "), consequence),
				Suggestion: "Break the cycle: extract the shared declarations into a third package both sides can import, or invert one dependency behind an interface defined by the consumer.",
				Source:     "static",
			})
		case ix.self[comp[0]]:
			pkg := comp[0]
			findings = append(findings, review.Finding{
				Severity: review.SeverityWarning,
				File:     ix.locationFor(pkg, pkg),
				Category: "import-cycle",
				Message: fmt.Sprintf("package %s imports itself (%s -> %s); Go forbids import cycles, so this tree does not build as-is",
					pkg, pkg, pkg),
				Suggestion: "Remove the self-import; declarations in the same package need no qualifier.",
				Source:     "static",
			})
		}
	}
	return findings
}

// concreteCycle returns one actual cycle through the smallest package
// of a strongly connected component, in import order. Reporting the
// component as a sorted list would claim edges that may not exist;
// the evidence must be a path the graph really contains.
func concreteCycle(comp []string, adj map[string][]string) []string {
	inComp := map[string]bool{}
	start := comp[0]
	for _, p := range comp {
		inComp[p] = true
		if p < start {
			start = p
		}
	}
	var path []string
	visited := map[string]bool{}
	var dfs func(pkg string) []string
	dfs = func(pkg string) []string {
		path = append(path, pkg)
		visited[pkg] = true
		for _, next := range adj[pkg] { // adjacency is sorted
			if !inComp[next] {
				continue
			}
			if next == start {
				return append([]string{}, path...)
			}
			if visited[next] {
				continue
			}
			if cycle := dfs(next); cycle != nil {
				return cycle
			}
		}
		path = path[:len(path)-1]
		return nil
	}
	return dfs(start)
}

func (ix *ruleIndex) highCouplingFindings() []review.Finding {
	if len(ix.localPkgs) == 0 {
		return nil
	}
	fanOuts := make([]int, 0, len(ix.localPkgs))
	for pkg := range ix.localPkgs {
		fanOuts = append(fanOuts, len(ix.imports[pkg]))
	}
	median := medianInt(fanOuts)
	required := highCouplingMinFanOut
	if byMedian := int(math.Ceil(highCouplingMedianFactor * median)); byMedian > required {
		required = byMedian
	}

	var pkgs []string
	for pkg := range ix.localPkgs {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	var findings []review.Finding
	for _, pkg := range pkgs {
		targets := ix.imports[pkg]
		if len(targets) < required {
			continue
		}
		shown := targets
		suffix := ""
		if len(shown) > 12 {
			suffix = fmt.Sprintf(", and %d more", len(shown)-12)
			shown = shown[:12]
		}
		findings = append(findings, review.Finding{
			Severity: review.SeverityWarning,
			File:     ix.locationFor(pkg, ""),
			Category: "high-coupling",
			Message: fmt.Sprintf("package %s imports %d distinct local packages (median %s across %d local packages; outlier threshold %d): %s%s",
				pkg, len(targets), formatMedian(median), len(ix.localPkgs), required,
				strings.Join(shown, ", "), suffix),
			Suggestion: "Split the package by responsibility, or introduce a facade so consumers depend on one narrow package instead of this one depending on everything.",
			Source:     "static",
		})
	}
	return findings
}

// hubFileFindings ranks non-test files by weighted degree: every
// call/reference/import edge touching the file node or a symbol it
// defines counts once per file (an edge between two symbols of the
// same file counts once, not twice — internal cohesion is not
// external centrality). Containment edges never count.
func (ix *ruleIndex) hubFileFindings() []review.Finding {
	var files []Node
	for _, n := range ix.nodes {
		if n.Kind == KindFile && !n.Test {
			files = append(files, n)
		}
	}
	if len(files) < hubFileMinFiles {
		return nil
	}
	// fileOf maps a node ID (file or symbol) to the file node ID
	// that owns it. Defines edges are authoritative; a symbol's
	// File field is the fallback for graphs without defines edges.
	fileOf := map[string]string{}
	fileByPath := map[string]string{}
	for _, f := range files {
		fileOf[f.ID] = f.ID
		if p := filePath(f); p != "" {
			if cur, ok := fileByPath[p]; !ok || f.ID < cur {
				fileByPath[p] = f.ID
			}
		}
	}
	symbolsPerFile := map[string]int{}
	for _, e := range ix.edges {
		if e.Kind != EdgeDefines {
			continue
		}
		if _, isFile := fileOf[e.From]; isFile {
			if _, assigned := fileOf[e.To]; !assigned {
				fileOf[e.To] = e.From
				symbolsPerFile[e.From]++
			}
		}
	}
	for _, n := range ix.nodes {
		if n.Kind == KindPackage || n.Kind == KindFile {
			continue
		}
		if _, assigned := fileOf[n.ID]; assigned {
			continue
		}
		if fid, ok := fileByPath[n.File]; ok && n.File != "" {
			fileOf[n.ID] = fid
			symbolsPerFile[fid]++
		}
	}

	degree := map[string]int{}
	for _, e := range ix.edges {
		switch e.Kind {
		case EdgeCalls, EdgeReferences, EdgeImports:
		default:
			continue
		}
		count := e.Count
		if count < 1 {
			count = 1
		}
		fromFile, fromOK := fileOf[e.From]
		toFile, toOK := fileOf[e.To]
		if fromOK {
			degree[fromFile] += count
		}
		if toOK && toFile != fromFile {
			degree[toFile] += count
		}
	}

	degrees := make([]int, 0, len(files))
	for _, f := range files {
		degrees = append(degrees, degree[f.ID])
	}
	median := medianInt(degrees)
	required := hubFileMinDegree
	if byMedian := int(math.Ceil(hubFileMedianFactor * median)); byMedian > required {
		required = byMedian
	}

	sort.Slice(files, func(i, j int) bool { return filePath(files[i]) < filePath(files[j]) })
	var findings []review.Finding
	for _, f := range files {
		d := degree[f.ID]
		if d < required {
			continue
		}
		findings = append(findings, review.Finding{
			Severity: review.SeverityInfo,
			File:     filePath(f),
			Category: "hub-file",
			Message: fmt.Sprintf("file has weighted degree %d across %d defined symbols (median %s across %d non-test files; outlier threshold %d); much of the codebase routes through it, so changes here have a wide blast radius",
				d, symbolsPerFile[f.ID], formatMedian(median), len(files), required),
			Suggestion: "Consider splitting the file by responsibility so unrelated changes stop touching the same hub; check the impact of its most-connected symbols before editing.",
			Source:     "static",
		})
	}
	return findings
}

func (ix *ruleIndex) unusedExportFindings(parseErrors int) []review.Finding {
	if parseErrors > 0 {
		// A file that failed to parse may hold the only reference.
		// Absence of evidence is not evidence here.
		return nil
	}
	// Incoming call/reference sources per symbol. Self-references
	// (recursion, a var's own initializer) do not count as use, and
	// neither does a method referencing its own receiver type: a
	// type used only by its own methods is still a dead cluster.
	incoming := map[string]map[string]bool{}
	for _, e := range ix.edges {
		if e.Kind != EdgeCalls && e.Kind != EdgeReferences {
			continue
		}
		if e.From == e.To {
			continue
		}
		target, ok := ix.byID[e.To]
		if ok && target.Kind == KindType {
			if src, srcOK := ix.byID[e.From]; srcOK && src.Kind == KindMethod &&
				src.Package == target.Package &&
				strings.HasPrefix(src.Name, target.Name+".") {
				continue
			}
		}
		if incoming[e.To] == nil {
			incoming[e.To] = map[string]bool{}
		}
		incoming[e.To][e.From] = true
	}

	var findings []review.Finding
	for _, n := range ix.nodes {
		if !n.Exported || n.Test || n.External || n.File == "" {
			continue
		}
		switch n.Kind {
		case KindFunction, KindType, KindVar, KindConst:
		default:
			// Methods are excluded: interface satisfaction is
			// implicit, so a method with no call edges may be
			// exactly the one an interface dispatches to.
			continue
		}
		if n.Name == "main" || n.Name == "init" || isTestEntryPoint(n.Name) {
			continue
		}
		if isGeneratedFile(n.File) {
			continue
		}
		scope, confident := ix.exportScope(n.Package)
		if !confident {
			continue
		}
		if len(incoming[n.ID]) > 0 {
			continue
		}
		findings = append(findings, review.Finding{
			Severity: review.SeverityInfo,
			File:     n.File,
			Line:     n.Line,
			Category: "unused-export",
			Message: fmt.Sprintf("exported %s %s in %s package %s has 0 incoming call/reference edges in the scanned graph (heuristic: reflection, build-tagged or unscanned files may still use it)",
				n.Kind, n.Name, scope, n.Package),
			Suggestion: "If nothing outside the scanned graph uses it, unexport or remove it; confirm reflection and build-tagged files first.",
			Source:     "static",
		})
	}
	return findings
}

// exportScope reports whether an unused export in pkg is evidence of
// dead code, and how to describe the scope. Only two scopes qualify:
// main packages cannot be imported at all, and internal/ packages
// can only be imported from inside this tree, which the graph
// covers. Every other exported symbol may be public API consumed
// outside the repository, and flagging it would punish having an API.
func (ix *ruleIndex) exportScope(pkg string) (string, bool) {
	if node, ok := ix.localPkgs[pkg]; ok && node.Name == "main" {
		return "main", true
	}
	for _, segment := range strings.Split(pkg, "/") {
		if segment == "internal" {
			return "internal", true
		}
	}
	return "", false
}

// isTestEntryPoint matches the names the testing package discovers
// by reflection-like convention; they are entry points, not API.
func isTestEntryPoint(name string) bool {
	for _, prefix := range []string{"Test", "Benchmark", "Example", "Fuzz"} {
		if strings.HasPrefix(name, prefix) {
			rest := name[len(prefix):]
			if rest == "" || rest[0] == '_' || (rest[0] >= 'A' && rest[0] <= 'Z') || (rest[0] >= '0' && rest[0] <= '9') {
				return true
			}
		}
	}
	return false
}

func isGeneratedFile(file string) bool {
	base := path.Base(file)
	return strings.HasSuffix(base, ".pb.go") ||
		strings.HasSuffix(base, "_generated.go") ||
		strings.HasPrefix(base, "zz_generated")
}

// medianInt returns the median of values (mean of the two middle
// values for an even count), or 0 for an empty slice.
func medianInt(values []int) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]int{}, values...)
	sort.Ints(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return float64(sorted[mid])
	}
	return float64(sorted[mid-1]+sorted[mid]) / 2
}

// formatMedian renders a median without a trailing ".0" but keeps a
// real ".5": evidence numbers must read exactly as computed.
func formatMedian(m float64) string {
	if m == math.Trunc(m) {
		return fmt.Sprintf("%d", int(m))
	}
	return fmt.Sprintf("%.1f", m)
}
