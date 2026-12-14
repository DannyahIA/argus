package graph

import (
	"go/ast"
	"strconv"
	"strings"
)

// indexDecls records every top-level declaration as a symbol node,
// resolves each file's imports, and remembers struct field types for
// later method-call resolution.
func (b *builder) indexDecls() {
	for _, f := range b.files {
		if f.ast == nil {
			continue
		}
		b.indexImports(f)
		for _, decl := range f.ast.Decls {
			b.indexDecl(f, decl)
		}
	}
}

// indexImports maps import aliases to paths and adds imports edges
// from the file (and its package) to each imported package.
func (b *builder) indexImports(f *fileInfo) {
	for _, spec := range f.ast.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		alias := importAlias(importPath)
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		if alias == "_" || alias == "." {
			continue // side-effect / dot imports cannot be resolved by name
		}
		f.imports[alias] = importPath
		pkgName, local := b.localPkgs[importPath]
		if !local {
			pkgName = alias
		}
		pkgID := packageID(importPath, pkgName)
		b.addNode(&Node{
			ID: pkgID, Kind: KindPackage, Name: pkgName,
			Package: importPath, External: !local,
		})
		b.addEdge("file:"+f.rel, pkgID, EdgeImports)
		// External test packages (package foo_test) share foo's
		// import path, so their imports must not become package
		// edges: foo_test -> helper -> foo is not a cycle. The
		// file-level edge above keeps the dependency visible.
		if !strings.HasSuffix(f.pkgName, "_test") {
			b.addEdge(packageID(f.pkgPath, f.pkgName), pkgID, EdgeImports)
		}
	}
}

func (b *builder) indexDecl(f *fileInfo, decl ast.Decl) {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		b.indexFunc(f, d)
	case *ast.GenDecl:
		b.indexGenDecl(f, d)
	}
}

func (b *builder) indexFunc(f *fileInfo, d *ast.FuncDecl) {
	kind, name := KindFunction, d.Name.Name
	if d.Recv != nil && len(d.Recv.List) > 0 {
		kind = KindMethod
		if recv, ok := baseTypeName(d.Recv.List[0].Type); ok {
			name = recv + "." + d.Name.Name
		}
	}
	id := b.addSymbol(f, kind, name, d.Name)
	b.decls = append(b.decls, declInfo{nodeID: id, file: f, decl: d})
	if kind == KindMethod {
		if b.methods[f.pkgPath] == nil {
			b.methods[f.pkgPath] = map[string]string{}
		}
		b.methods[f.pkgPath][name] = id
		b.methodNames[d.Name.Name] = append(b.methodNames[d.Name.Name], id)
	}
}

func (b *builder) indexGenDecl(f *fileInfo, d *ast.GenDecl) {
	kind := map[string]string{"type": KindType, "var": KindVar, "const": KindConst}[d.Tok.String()]
	if kind == "" {
		return // import declarations are handled by indexImports
	}
	for _, spec := range d.Specs {
		switch s := spec.(type) {
		case *ast.TypeSpec:
			id := b.addSymbol(f, kind, s.Name.Name, s.Name)
			b.decls = append(b.decls, declInfo{nodeID: id, file: f, decl: d})
			b.indexStructFields(f, s)
		case *ast.ValueSpec:
			for _, name := range s.Names {
				id := b.addSymbol(f, kind, name.Name, name)
				b.decls = append(b.decls, declInfo{nodeID: id, file: f, decl: d})
			}
		}
	}
}

// addSymbol creates the symbol node, its defines edge and index entry.
func (b *builder) addSymbol(f *fileInfo, kind, name string, ident *ast.Ident) string {
	id := symbolID(f.pkgPath, name)
	b.addNode(&Node{
		ID: id, Kind: kind, Name: name, Package: f.pkgPath,
		File: f.rel, Line: f.fset.Position(ident.Pos()).Line,
		Exported: ast.IsExported(name[strings.LastIndex(name, ".")+1:]),
		Test:     strings.HasSuffix(f.rel, "_test.go"),
	})
	b.addEdge("file:"+f.rel, id, EdgeDefines)
	if kind != KindMethod {
		if b.symbols[f.pkgPath] == nil {
			b.symbols[f.pkgPath] = map[string]string{}
		}
		if _, seen := b.symbols[f.pkgPath][name]; !seen {
			b.symbols[f.pkgPath][name] = id
		}
	}
	return id
}

// indexStructFields remembers field types so s.field.Method() calls
// can be resolved to the field type's methods.
func (b *builder) indexStructFields(f *fileInfo, s *ast.TypeSpec) {
	st, ok := s.Type.(*ast.StructType)
	if !ok {
		return
	}
	fields := map[string]typeRef{}
	for _, field := range st.Fields.List {
		ref, ok := b.exprTypeRef(f, field.Type)
		if !ok {
			continue
		}
		for _, name := range field.Names {
			fields[name.Name] = ref
		}
	}
	if len(fields) > 0 {
		b.structs[f.pkgPath+"."+s.Name.Name] = fields
	}
}

// baseTypeName returns the named type at the core of a receiver or
// type expression: *Store -> "Store", List[T] -> "List".
func baseTypeName(expr ast.Expr) (string, bool) {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name, true
	case *ast.StarExpr:
		return baseTypeName(t.X)
	case *ast.IndexExpr:
		return baseTypeName(t.X)
	case *ast.IndexListExpr:
		return baseTypeName(t.X)
	case *ast.ParenExpr:
		return baseTypeName(t.X)
	}
	return "", false
}

// exprTypeRef resolves a type expression to a named type, when it has
// one: Store, *pkg.Store, []Store, map[string]*Store all resolve.
func (b *builder) exprTypeRef(f *fileInfo, expr ast.Expr) (typeRef, bool) {
	switch t := expr.(type) {
	case *ast.Ident:
		return typeRef{pkgPath: f.pkgPath, name: t.Name}, true
	case *ast.SelectorExpr:
		if pkg, ok := t.X.(*ast.Ident); ok {
			if importPath, isImport := f.imports[pkg.Name]; isImport {
				return typeRef{pkgPath: importPath, name: t.Sel.Name}, true
			}
		}
	case *ast.StarExpr:
		return b.exprTypeRef(f, t.X)
	case *ast.ArrayType:
		return b.exprTypeRef(f, t.Elt)
	case *ast.MapType:
		return b.exprTypeRef(f, t.Value)
	case *ast.ChanType:
		return b.exprTypeRef(f, t.Value)
	case *ast.Ellipsis:
		return b.exprTypeRef(f, t.Elt)
	case *ast.ParenExpr:
		return b.exprTypeRef(f, t.X)
	case *ast.IndexExpr:
		return b.exprTypeRef(f, t.X)
	case *ast.IndexListExpr:
		return b.exprTypeRef(f, t.X)
	}
	return typeRef{}, false
}

// lookupSymbol finds a top-level symbol or method by package and name.
func (b *builder) lookupSymbol(pkgPath, name string) (string, bool) {
	if id, ok := b.symbols[pkgPath][name]; ok {
		return id, true
	}
	id, ok := b.methods[pkgPath][name]
	return id, ok
}
