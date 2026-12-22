// Package graph builds a dependency graph of a Go codebase using only
// go/parser and go/ast from the standard library.
//
// Nodes are packages, files and symbols (functions, methods, types,
// variables and constants). Edges record containment (package -> file
// -> symbol), imports, calls and references between symbols.
//
// Resolution is deliberately heuristic: there is no type checker, so
// calls and references are resolved by name within a package, through
// import aliases to local packages, and — for method calls — through
// receiver/parameter/local variable types when they can be read from
// the syntax. That is enough to rank files for LLM context selection,
// which is what the graph exists for; it is not a compiler.
package graph

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Node kinds.
const (
	KindPackage  = "package"
	KindFile     = "file"
	KindFunction = "function"
	KindMethod   = "method"
	KindType     = "type"
	KindVar      = "var"
	KindConst    = "const"
)

// Edge kinds.
const (
	EdgeContains   = "contains"   // package -> file
	EdgeDefines    = "defines"    // file -> symbol
	EdgeImports    = "imports"    // file/package -> package
	EdgeCalls      = "calls"      // symbol -> symbol
	EdgeReferences = "references" // symbol -> symbol
)

// Node is one vertex of the graph.
type Node struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Package  string `json:"package,omitempty"` // import path, for files and symbols
	File     string `json:"file,omitempty"`    // path relative to the root
	Line     int    `json:"line,omitempty"`
	Exported bool   `json:"exported,omitempty"`
	External bool   `json:"external,omitempty"` // package outside the reviewed tree
	Test     bool   `json:"test,omitempty"`
	Size     int64  `json:"size,omitempty"`     // file size in bytes
	Language string `json:"language,omitempty"` // "go" or "typescript"
}

// Edge is a directed, deduplicated relationship between two nodes.
// Count records how many times the relationship was observed.
type Edge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

// Graph is the built dependency graph of one repository tree.
type Graph struct {
	Nodes       []Node `json:"nodes"`
	Edges       []Edge `json:"edges"`
	ParseErrors int    `json:"parse_errors,omitempty"`

	root  string
	index map[string]*Node
}

// maxFileSize mirrors scan.DefaultMaxFileSize: larger files are not parsed.
const maxFileSize = 256 * 1024

var skipDirs = map[string]bool{
	".git": true, "vendor": true, "node_modules": true,
	".idea": true, ".vscode": true, "dist": true, "build": true,
}

type fileInfo struct {
	rel     string // slash-separated, relative to root
	abs     string
	size    int64
	pkgPath string // import path of the containing package
	pkgName string
	ast     *ast.File
	fset    *token.FileSet
	imports map[string]string // alias -> import path
}

type declInfo struct {
	nodeID string
	file   *fileInfo
	decl   ast.Decl
}

type builder struct {
	root        string
	nodes       map[string]*Node
	edges       map[string]*Edge
	files       []*fileInfo
	modules     map[string]string // dir (rel, slash) -> module path
	localPkgs   map[string]string // import path -> package name (non-test)
	symbols     map[string]map[string]string
	methods     map[string]map[string]string // pkgPath -> "Type.Method" -> node ID
	methodNames map[string][]string          // method name -> node IDs
	structs     map[string]map[string]typeRef
	decls       []declInfo
	parseErrors int
	tsFiles     []*tsFile
	tsByRel     map[string]*tsFile
}

// typeRef identifies a named type: a package import path plus a name.
type typeRef struct {
	pkgPath string
	name    string
}

// Build walks root, parses every Go file it finds and returns the
// dependency graph. Files that fail to parse are counted in
// ParseErrors and contribute a file node but no symbols. A tree with
// no Go files yields an empty graph, not an error.
func Build(root string) (*Graph, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("graph: %s is not a directory", root)
	}
	b := &builder{
		root:        root,
		nodes:       map[string]*Node{},
		edges:       map[string]*Edge{},
		modules:     map[string]string{},
		localPkgs:   map[string]string{},
		symbols:     map[string]map[string]string{},
		methods:     map[string]map[string]string{},
		methodNames: map[string][]string{},
		structs:     map[string]map[string]typeRef{},
		tsByRel:     map[string]*tsFile{},
	}
	if err := b.collect(); err != nil {
		return nil, err
	}
	b.indexDecls()
	b.indexReferences()
	b.indexTS()
	return b.finish(), nil
}

// collect walks the tree, records go.mod files and parses Go sources.
func (b *builder) collect() error {
	var goFiles, tsFiles []string
	err := filepath.WalkDir(b.root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if p != b.root && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		// Never follow a symlink out of the reviewed tree: the
		// target would be parsed into the graph and its content
		// selected as LLM context.
		if d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(b.root, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.Name() == "go.mod":
			if mod := readModulePath(p); mod != "" {
				b.modules[path.Dir(rel)] = mod
			}
		case strings.HasSuffix(d.Name(), ".go"):
			goFiles = append(goFiles, rel)
		case isTSFile(d.Name()):
			tsFiles = append(tsFiles, rel)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(goFiles)
	for _, rel := range goFiles {
		b.parseFile(rel)
	}
	b.collectTS(tsFiles)
	return nil
}

// readModulePath extracts the module path from a go.mod file.
func readModulePath(p string) string {
	data, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") || strings.HasPrefix(line, "module\t") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				return fields[1]
			}
		}
	}
	return ""
}

// importPathFor returns the import path of the package containing the
// file at rel, using the nearest enclosing go.mod. Without a go.mod
// the directory itself is the (best-effort) package path.
func (b *builder) importPathFor(rel string) string {
	dir := path.Dir(rel)
	for d := dir; ; d = path.Dir(d) {
		if mod, ok := b.modules[d]; ok {
			if d == dir {
				return mod
			}
			return mod + "/" + strings.TrimPrefix(dir, d+"/")
		}
		if d == "." || d == "/" {
			break
		}
	}
	return dir
}

func (b *builder) parseFile(rel string) {
	abs := filepath.Join(b.root, filepath.FromSlash(rel))
	// Lstat, not Stat: a symlink must be refused here too, and the
	// size cap must measure the file that will actually be read.
	fi, err := os.Lstat(abs)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxFileSize {
		return
	}
	f := &fileInfo{rel: rel, abs: abs, size: fi.Size(), imports: map[string]string{}}
	f.pkgPath = b.importPathFor(rel)
	fset := token.NewFileSet()
	node, err := parser.ParseFile(fset, abs, nil, parser.SkipObjectResolution)
	if err != nil {
		b.parseErrors++
		f.pkgName = path.Base(f.pkgPath)
		b.addFileNodes(f)
		b.files = append(b.files, f)
		return
	}
	f.ast, f.fset, f.pkgName = node, fset, node.Name.Name
	if !strings.HasSuffix(rel, "_test.go") {
		if _, seen := b.localPkgs[f.pkgPath]; !seen {
			b.localPkgs[f.pkgPath] = f.pkgName
		}
	}
	b.addFileNodes(f)
	b.files = append(b.files, f)
}

// addFileNodes creates the package and file nodes plus the contains edge.
func (b *builder) addFileNodes(f *fileInfo) {
	pkgID := packageID(f.pkgPath, f.pkgName)
	b.addNode(&Node{ID: pkgID, Kind: KindPackage, Name: f.pkgName, Package: f.pkgPath, Language: "go"})
	fileID := "file:" + f.rel
	b.addNode(&Node{
		ID: fileID, Kind: KindFile, Name: path.Base(f.rel),
		Package: f.pkgPath, File: f.rel, Size: f.size,
		Test: strings.HasSuffix(f.rel, "_test.go"), Language: "go",
	})
	b.addEdge(pkgID, fileID, EdgeContains)
}

func packageID(pkgPath, pkgName string) string { return "pkg:" + pkgPath + "|" + pkgName }
func symbolID(pkgPath, name string) string     { return "sym:" + pkgPath + "." + name }

func (b *builder) addNode(n *Node) {
	if _, ok := b.nodes[n.ID]; !ok {
		b.nodes[n.ID] = n
	}
}

func (b *builder) addEdge(from, to, kind string) {
	if from == "" || to == "" {
		return
	}
	key := from + "\x00" + to + "\x00" + kind
	if e, ok := b.edges[key]; ok {
		e.Count++
		return
	}
	b.edges[key] = &Edge{From: from, To: to, Kind: kind, Count: 1}
}

// finish sorts nodes and edges deterministically and returns the graph.
func (b *builder) finish() *Graph {
	g := &Graph{root: b.root, ParseErrors: b.parseErrors, index: b.nodes}
	for _, n := range b.nodes {
		g.Nodes = append(g.Nodes, *n)
	}
	kindRank := map[string]int{KindPackage: 0, KindFile: 1}
	sort.Slice(g.Nodes, func(i, j int) bool {
		ri, rj := kindRank[g.Nodes[i].Kind], kindRank[g.Nodes[j].Kind]
		if _, ok := kindRank[g.Nodes[i].Kind]; !ok {
			ri = 2
		}
		if _, ok := kindRank[g.Nodes[j].Kind]; !ok {
			rj = 2
		}
		if ri != rj {
			return ri < rj
		}
		return g.Nodes[i].ID < g.Nodes[j].ID
	})
	for _, e := range b.edges {
		g.Edges = append(g.Edges, *e)
	}
	sort.Slice(g.Edges, func(i, j int) bool {
		if g.Edges[i].From != g.Edges[j].From {
			return g.Edges[i].From < g.Edges[j].From
		}
		if g.Edges[i].To != g.Edges[j].To {
			return g.Edges[i].To < g.Edges[j].To
		}
		return g.Edges[i].Kind < g.Edges[j].Kind
	})
	return g
}

// NodeByID returns the node with the given ID, if present.
func (g *Graph) NodeByID(id string) (Node, bool) {
	n, ok := g.index[id]
	if !ok {
		return Node{}, false
	}
	return *n, true
}

// Counts returns how many nodes of each kind the graph holds.
func (g *Graph) Counts() map[string]int {
	counts := map[string]int{}
	for _, n := range g.Nodes {
		counts[n.Kind]++
	}
	return counts
}

// Summary is a one-line description of the graph, for report headers.
func (g *Graph) Summary() string {
	counts := g.Counts()
	local, external := 0, 0
	for _, n := range g.Nodes {
		if n.Kind == KindPackage {
			if n.External {
				external++
			} else {
				local++
			}
		}
	}
	symbols := len(g.Nodes) - counts[KindPackage] - counts[KindFile]
	return fmt.Sprintf("%d local %s (+%d external), %d files, %d symbols, %d edges",
		local, plural(local, "package"), external, counts[KindFile], symbols, len(g.Edges))
}

// EntryPoints returns the graph's likely entry points: main functions
// first, then exported functions and methods, sorted by name.
func (g *Graph) EntryPoints() []Node {
	var mains, exported []Node
	for _, n := range g.Nodes {
		if n.Kind != KindFunction && n.Kind != KindMethod {
			continue
		}
		if n.Name == "main" && n.Package != "" && path.Base(n.Package) == "main" || n.Name == "main" && strings.HasSuffix(n.File, "main.go") {
			mains = append(mains, n)
		} else if n.Exported && !n.Test {
			exported = append(exported, n)
		}
	}
	sort.Slice(exported, func(i, j int) bool { return exported[i].ID < exported[j].ID })
	return append(mains, exported...)
}

// Degree returns, per node ID, the number of call/reference/import
// edges touching the node (containment excluded).
func (g *Graph) Degree() map[string]int {
	degree := map[string]int{}
	for _, e := range g.Edges {
		if e.Kind == EdgeContains || e.Kind == EdgeDefines {
			continue
		}
		degree[e.From] += e.Count
		degree[e.To] += e.Count
	}
	return degree
}

// TopSymbols returns the n most-connected symbols, most connected first.
func (g *Graph) TopSymbols(n int) []Node {
	degree := g.Degree()
	var syms []Node
	for _, node := range g.Nodes {
		if node.Kind != KindPackage && node.Kind != KindFile {
			syms = append(syms, node)
		}
	}
	sort.Slice(syms, func(i, j int) bool {
		if degree[syms[i].ID] != degree[syms[j].ID] {
			return degree[syms[i].ID] > degree[syms[j].ID]
		}
		return syms[i].ID < syms[j].ID
	})
	if len(syms) > n {
		syms = syms[:n]
	}
	return syms
}

// importAlias guesses the local name of an imported package when the
// import has no explicit alias: the last path element, skipping a
// trailing major-version element such as "v2".
func importAlias(importPath string) string {
	parts := strings.Split(importPath, "/")
	last := parts[len(parts)-1]
	if len(parts) > 1 && len(last) > 1 && last[0] == 'v' {
		if _, err := strconv.Atoi(last[1:]); err == nil {
			return parts[len(parts)-2]
		}
	}
	return last
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
