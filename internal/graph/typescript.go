package graph

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/DannyahIA/argus/internal/parse"
	"github.com/DannyahIA/argus/internal/parse/typescript"
)

// TypeScript support (v4): .ts/.tsx files are parsed by Argus's own
// stdlib-only parse engine (internal/parse) and folded into the same
// graph as Go. A TS file is a module: its directory is its package,
// its top-level declarations are symbols, relative imports resolve to
// files (including index.ts), and calls resolve by name through
// imports and within the file — the same heuristic contract as Go,
// no type checker.

type tsFile struct {
	rel     string
	size    int64
	root    *parse.Node
	pkgPath string              // directory, "." for root
	imports map[string]tsImport // local name -> origin
	symbols map[string]string   // declared name -> node ID
}

type tsImport struct {
	file string // resolved local file, "" when external/unresolved
	name string // original exported name ("default" for default)
}

func isTSFile(name string) bool {
	return (strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".tsx")) &&
		!strings.HasSuffix(name, ".d.ts")
}

func isTSTest(rel string) bool {
	return strings.Contains(rel, ".test.") || strings.Contains(rel, ".spec.") ||
		strings.Contains(rel, "__tests__/")
}

func tsPackage(rel string) string {
	dir := path.Dir(rel)
	if dir == "." {
		return "."
	}
	return dir
}

func tsSymbolID(rel, name string) string { return "sym:" + rel + "#" + name }

func (b *builder) collectTS(rels []string) {
	sort.Strings(rels)
	for _, rel := range rels {
		abs := filepath.Join(b.root, filepath.FromSlash(rel))
		fi, err := os.Lstat(abs)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxFileSize {
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		f := &tsFile{
			rel: rel, size: fi.Size(), pkgPath: tsPackage(rel),
			root:    typescript.Parse(string(data), strings.HasSuffix(rel, ".tsx")),
			imports: map[string]tsImport{},
			symbols: map[string]string{},
		}
		if len(parse.Query(f.root, "error")) > 0 {
			// Tolerant parsing: errors are nodes, not failures.
			// Count files with error nodes so rules that need
			// confidence (unused-export) can stand down.
			b.parseErrors++
		}
		b.tsFiles = append(b.tsFiles, f)
		b.tsByRel[rel] = f
		pkgID := packageID("ts:"+f.pkgPath, path.Base(f.pkgPath))
		if f.pkgPath == "." {
			pkgID = packageID("ts:.", ".")
		}
		b.addNode(&Node{ID: pkgID, Kind: KindPackage, Name: path.Base(f.pkgPath), Package: f.pkgPath, Language: "typescript"})
		fileID := "file:" + rel
		b.addNode(&Node{
			ID: fileID, Kind: KindFile, Name: path.Base(rel),
			Package: f.pkgPath, File: rel, Size: f.size,
			Test: isTSTest(rel), Language: "typescript",
		})
		b.addEdge(pkgID, fileID, EdgeContains)
	}
}

var tsKinds = map[string]string{
	"function": KindFunction, "arrow_function": KindFunction,
	"class": KindType, "interface": KindType, "type_alias": KindType,
	"enum": KindType, "variable": KindVar,
}

func (b *builder) indexTS() {
	// Declarations first, so imports and calls can resolve.
	for _, f := range b.tsFiles {
		b.indexTSDecls(f)
	}
	for _, f := range b.tsFiles {
		b.indexTSImports(f)
	}
	for _, f := range b.tsFiles {
		b.indexTSCalls(f)
	}
}

func (b *builder) indexTSDecls(f *tsFile) {
	exported := map[string]bool{}
	for _, e := range parse.Query(f.root, "export") {
		if e.Attrs["source"] == "" {
			name := e.Attrs["local"]
			if name == "" {
				name = e.Name
			}
			exported[name] = true
		}
	}
	var walk func(n *parse.Node, className string)
	walk = func(n *parse.Node, className string) {
		for _, child := range n.Children {
			switch child.Kind {
			case "class":
				id := b.addTSSymbol(f, KindType, child.Name, child, exported)
				_ = id
				walk(child, child.Name)
			case "method":
				name := child.Name
				if prop := child.Attrs["property"]; prop != "" && (name == "get" || name == "set") {
					name = prop
				}
				full := name
				if className != "" {
					full = className + "." + name
				}
				b.addTSSymbol(f, KindMethod, full, child, exported)
				walk(child, className)
			case "function", "interface", "type_alias", "enum":
				if className == "" && n.Kind == "program" {
					b.addTSSymbol(f, tsKinds[child.Kind], child.Name, child, exported)
				}
				walk(child, className)
			case "variable":
				kind := KindVar
				for _, c := range child.Children {
					if c.Kind == "arrow_function" || c.Kind == "function" {
						kind = KindFunction
					}
				}
				if n.Kind == "program" {
					b.addTSSymbol(f, kind, child.Name, child, exported)
				}
				walk(child, className)
			default:
				walk(child, className)
			}
		}
	}
	walk(f.root, "")
}

func (b *builder) addTSSymbol(f *tsFile, kind, name string, n *parse.Node, exported map[string]bool) string {
	if name == "" {
		return ""
	}
	id := tsSymbolID(f.rel, name)
	isExp := exported[name] || n.Attrs["exported"] == "true"
	// Class members inherit nothing; a method of an exported class
	// is reachable, mark exported when the class is.
	if kind == KindMethod {
		if cls, _, ok := strings.Cut(name, "."); ok && exported[cls] {
			isExp = true
		}
	}
	b.addNode(&Node{
		ID: id, Kind: kind, Name: name, Package: f.pkgPath,
		File: f.rel, Line: n.Line, Exported: isExp,
		Test: isTSTest(f.rel), Language: "typescript",
	})
	b.addEdge("file:"+f.rel, id, EdgeDefines)
	if _, seen := f.symbols[name]; !seen {
		f.symbols[name] = id
	}
	return id
}

// resolveTSImport resolves a relative specifier to a collected file.
func (b *builder) resolveTSImport(fromRel, source string) string {
	if !strings.HasPrefix(source, ".") {
		return ""
	}
	base := path.Clean(path.Join(path.Dir(fromRel), source))
	// ESM style: './store.js' means store.ts on disk.
	base = strings.TrimSuffix(strings.TrimSuffix(base, ".js"), ".jsx")
	candidates := []string{
		base, base + ".ts", base + ".tsx",
		base + "/index.ts", base + "/index.tsx",
	}
	for _, c := range candidates {
		if _, ok := b.tsByRel[c]; ok {
			return c
		}
	}
	return ""
}

func (b *builder) indexTSImports(f *tsFile) {
	fileID := "file:" + f.rel
	pkgID := packageID("ts:"+f.pkgPath, path.Base(f.pkgPath))
	if f.pkgPath == "." {
		pkgID = packageID("ts:.", ".")
	}
	addImport := func(source string) string {
		target := b.resolveTSImport(f.rel, source)
		if target != "" {
			b.addEdge(fileID, "file:"+target, EdgeImports)
			tf := b.tsByRel[target]
			tPkg := packageID("ts:"+tf.pkgPath, path.Base(tf.pkgPath))
			if tf.pkgPath == "." {
				tPkg = packageID("ts:.", ".")
			}
			if tPkg != pkgID {
				b.addEdge(pkgID, tPkg, EdgeImports)
			}
			return target
		}
		if !strings.HasPrefix(source, ".") {
			extID := packageID("ext:"+source, source)
			b.addNode(&Node{ID: extID, Kind: KindPackage, Name: source, Package: source, External: true, Language: "typescript"})
			b.addEdge(fileID, extID, EdgeImports)
		}
		return ""
	}
	for _, imp := range parse.Query(f.root, "import") {
		source := imp.Attrs["source"]
		target := addImport(source)
		if d := imp.Attrs["default"]; d != "" {
			f.imports[d] = tsImport{file: target, name: "default"}
		}
		if ns := imp.Attrs["namespace"]; ns != "" {
			f.imports[ns] = tsImport{file: target, name: "*"}
		}
		for _, part := range strings.Split(imp.Attrs["names"], ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			orig, local := part, part
			if i := strings.Index(part, " as "); i >= 0 {
				orig = strings.TrimSpace(part[:i])
				local = strings.TrimSpace(part[i+4:])
			}
			orig = strings.TrimPrefix(orig, "type ")
			f.imports[local] = tsImport{file: target, name: orig}
		}
	}
	// Re-exports are dependencies too.
	for _, e := range parse.Query(f.root, "export") {
		if src := e.Attrs["source"]; src != "" {
			addImport(src)
		}
	}
}

func (b *builder) indexTSCalls(f *tsFile) {
	// Method name -> node IDs across TS, for receiver calls.
	var walk func(n *parse.Node, enclosing string)
	walk = func(n *parse.Node, enclosing string) {
		for _, child := range n.Children {
			next := enclosing
			switch child.Kind {
			case "function", "arrow_function", "variable", "class":
				if id, ok := f.symbols[child.Name]; ok {
					next = id
				}
			case "method":
				// Find by suffix; class name unknown here.
				for name, id := range f.symbols {
					if strings.HasSuffix(name, "."+child.Name) {
						next = id
						break
					}
				}
			case "call":
				if enclosing != "" {
					if target := b.resolveTSCall(f, child); target != "" && target != enclosing {
						b.addEdge(enclosing, target, EdgeCalls)
					}
				}
			}
			walk(child, next)
		}
	}
	walk(f.root, "")
}

func (b *builder) resolveTSCall(f *tsFile, call *parse.Node) string {
	name := call.Name
	receiver := call.Attrs["receiver"]
	if receiver != "" {
		// ns.fn() through a namespace import.
		root := strings.Split(receiver, ".")[0]
		if imp, ok := f.imports[root]; ok && imp.file != "" {
			if tf := b.tsByRel[imp.file]; tf != nil {
				if id, ok := tf.symbols[name]; ok {
					return id
				}
			}
		}
		// obj.method(): unique method by name across TS files.
		var matches []string
		for _, tf := range b.tsFiles {
			for symName, id := range tf.symbols {
				if strings.HasSuffix(symName, "."+name) {
					matches = append(matches, id)
				}
			}
		}
		if len(matches) == 1 {
			return matches[0]
		}
		return ""
	}
	if imp, ok := f.imports[name]; ok && imp.file != "" {
		tf := b.tsByRel[imp.file]
		if tf == nil {
			return ""
		}
		if imp.name == "default" {
			// Default export: the exported symbol of that file,
			// when exactly one candidate is marked exported.
			var exported []string
			for symName, id := range tf.symbols {
				if node, ok := b.nodes[id]; ok && node.Exported && !strings.Contains(symName, ".") {
					exported = append(exported, id)
				}
			}
			if len(exported) == 1 {
				return exported[0]
			}
			return ""
		}
		if id, ok := tf.symbols[imp.name]; ok {
			return id
		}
		return ""
	}
	if id, ok := f.symbols[name]; ok {
		return id
	}
	return ""
}
