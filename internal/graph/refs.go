package graph

import "go/ast"

// indexReferences walks every declaration body and signature and adds
// calls/references edges to the symbols it mentions.
func (b *builder) indexReferences() {
	for _, d := range b.decls {
		b.walkDecl(d)
	}
}

// walkDecl resolves references inside one declaration. Identifiers
// that are definitions, selector names, struct-literal keys or local
// variables are skipped, so edges only point at real declarations.
func (b *builder) walkDecl(d declInfo) {
	skip := definitionIdents(d)
	callTargets := map[*ast.SelectorExpr]bool{}
	locals := map[string]bool{}
	varTypes := map[string]typeRef{}
	collectLocals(d, locals, varTypes, b)

	ast.Inspect(d.decl, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				callTargets[sel] = true
			}
			b.resolveCall(d, node, varTypes, skip)
		case *ast.SelectorExpr:
			if !callTargets[node] {
				b.resolveSelectorRef(d, node, varTypes)
			}
		case *ast.Ident:
			if !skip[node] && !locals[node.Name] {
				b.resolveIdentRef(d, node)
			}
		}
		return true
	})
}

// definitionIdents returns the identifiers in a declaration that are
// definitions or names, not references: declaration names, selector
// names, struct-literal keys, field names and import aliases.
func definitionIdents(d declInfo) map[*ast.Ident]bool {
	skip := map[*ast.Ident]bool{}
	ast.Inspect(d.decl, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.SelectorExpr:
			skip[node.Sel] = true
			if x, ok := node.X.(*ast.Ident); ok {
				if _, isImport := d.file.imports[x.Name]; isImport {
					skip[x] = true
				}
			}
		case *ast.KeyValueExpr:
			if key, ok := node.Key.(*ast.Ident); ok {
				skip[key] = true
			}
		case *ast.Field:
			for _, name := range node.Names {
				skip[name] = true
			}
		case *ast.FuncDecl:
			skip[node.Name] = true
		case *ast.TypeSpec:
			skip[node.Name] = true
		case *ast.ValueSpec:
			for _, name := range node.Names {
				skip[name] = true
			}
		case *ast.ImportSpec:
			if node.Name != nil {
				skip[node.Name] = true
			}
		}
		return true
	})
	return skip
}

// collectLocals gathers local variable names (which shadow package
// symbols) and the types of variables that can be read syntactically:
// receiver, parameters, explicitly typed vars and composite literals.
func collectLocals(d declInfo, locals map[string]bool, varTypes map[string]typeRef, b *builder) {
	if fn, ok := d.decl.(*ast.FuncDecl); ok {
		if fn.Recv != nil {
			for _, field := range fn.Recv.List {
				b.noteTypedNames(d.file, field, locals, varTypes)
			}
		}
		if fn.Type.Params != nil {
			for _, field := range fn.Type.Params.List {
				b.noteTypedNames(d.file, field, locals, varTypes)
			}
		}
	}
	ast.Inspect(d.decl, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ValueSpec:
			for _, name := range node.Names {
				locals[name.Name] = true
				if node.Type != nil {
					if ref, ok := b.exprTypeRef(d.file, node.Type); ok {
						varTypes[name.Name] = ref
					}
				}
			}
		case *ast.AssignStmt:
			if node.Tok.String() == ":=" {
				b.noteShortVars(d, node, locals, varTypes)
			}
		case *ast.RangeStmt:
			for _, expr := range []ast.Expr{node.Key, node.Value} {
				if ident, ok := expr.(*ast.Ident); ok {
					locals[ident.Name] = true
				}
			}
		}
		return true
	})
}

func (b *builder) noteTypedNames(f *fileInfo, field *ast.Field, locals map[string]bool, varTypes map[string]typeRef) {
	ref, hasRef := b.exprTypeRef(f, field.Type)
	for _, name := range field.Names {
		locals[name.Name] = true
		if hasRef {
			varTypes[name.Name] = ref
		}
	}
}

// noteShortVars records `x := &Store{}` / `x := pkg.Store{}` types.
func (b *builder) noteShortVars(d declInfo, node *ast.AssignStmt, locals map[string]bool, varTypes map[string]typeRef) {
	for i, lhs := range node.Lhs {
		ident, ok := lhs.(*ast.Ident)
		if !ok {
			continue
		}
		locals[ident.Name] = true
		if i >= len(node.Rhs) {
			continue
		}
		rhs := node.Rhs[i]
		// x, err := pkg.New(): take x's type from New's first result.
		if call, ok := rhs.(*ast.CallExpr); ok && i == 0 {
			if ref, ok := b.resultType(d, call, varTypes); ok {
				varTypes[ident.Name] = ref
			}
		}
		if unary, ok := rhs.(*ast.UnaryExpr); ok {
			rhs = unary.X
		}
		if lit, ok := rhs.(*ast.CompositeLit); ok {
			if ref, ok := b.exprTypeRef(d.file, lit.Type); ok {
				varTypes[ident.Name] = ref
			}
		}
	}
}

// resolveCall adds a calls edge for a call expression when its target
// can be resolved, and marks the target so the reference pass does
// not double-count it.
func (b *builder) resolveCall(d declInfo, call *ast.CallExpr, varTypes map[string]typeRef, skip map[*ast.Ident]bool) {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		skip[fun] = true
		if id, ok := b.lookupSymbol(d.file.pkgPath, fun.Name); ok {
			b.addEdge(d.nodeID, id, EdgeCalls)
		}
	case *ast.SelectorExpr:
		skip[fun.Sel] = true
		if id, ok := b.resolveSelector(d, fun, varTypes, true); ok {
			b.addEdge(d.nodeID, id, EdgeCalls)
		}
	}
}

// resolveSelectorRef adds a references edge for a selector that is
// not a call target (e.g. a type, a package-level var, a method value).
func (b *builder) resolveSelectorRef(d declInfo, sel *ast.SelectorExpr, varTypes map[string]typeRef) {
	if id, ok := b.resolveSelector(d, sel, varTypes, false); ok && id != d.nodeID {
		b.addEdge(d.nodeID, id, EdgeReferences)
	}
}

// resolveSelector resolves pkg.Name and receiver.Method expressions.
func (b *builder) resolveSelector(d declInfo, sel *ast.SelectorExpr, varTypes map[string]typeRef, allowFallback bool) (string, bool) {
	if x, ok := sel.X.(*ast.Ident); ok {
		if importPath, isImport := d.file.imports[x.Name]; isImport {
			return b.lookupSymbol(importPath, sel.Sel.Name)
		}
		if ref, known := varTypes[x.Name]; known {
			return b.lookupSymbol(ref.pkgPath, ref.name+"."+sel.Sel.Name)
		}
		if allowFallback {
			return b.uniqueMethod(d.file.pkgPath, sel.Sel.Name)
		}
		return "", false
	}
	if inner, ok := sel.X.(*ast.SelectorExpr); ok {
		// s.field.Method(): resolve the field's type, then the method.
		if base, ok := inner.X.(*ast.Ident); ok {
			if ref, known := varTypes[base.Name]; known {
				if fieldRef, ok := b.structs[ref.pkgPath+"."+ref.name][inner.Sel.Name]; ok {
					return b.lookupSymbol(fieldRef.pkgPath, fieldRef.name+"."+sel.Sel.Name)
				}
			}
		}
	}
	return "", false
}

// uniqueMethod falls back to a method name that exists exactly once
// in the package — a documented heuristic for unknown receivers.
func (b *builder) uniqueMethod(pkgPath, name string) (string, bool) {
	var found string
	for method, id := range b.methods[pkgPath] {
		if len(method) > len(name) && method[len(method)-len(name)-1:] == "."+name {
			if found != "" {
				return "", false
			}
			found = id
		}
	}
	return found, found != ""
}

func (b *builder) resolveIdentRef(d declInfo, ident *ast.Ident) {
	if id, ok := b.lookupSymbol(d.file.pkgPath, ident.Name); ok && id != d.nodeID {
		b.addEdge(d.nodeID, id, EdgeReferences)
	}
}

// resultType reads the declared type of the first result of the
// function or method a call targets.
func (b *builder) resultType(d declInfo, call *ast.CallExpr, varTypes map[string]typeRef) (typeRef, bool) {
	var id string
	var ok bool
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		id, ok = b.lookupSymbol(d.file.pkgPath, fun.Name)
	case *ast.SelectorExpr:
		id, ok = b.resolveSelector(d, fun, varTypes, false)
	}
	if !ok {
		return typeRef{}, false
	}
	for _, target := range b.decls {
		fn, isFunc := target.decl.(*ast.FuncDecl)
		if isFunc && target.nodeID == id && fn.Type.Results != nil && len(fn.Type.Results.List) > 0 {
			return b.exprTypeRef(target.file, fn.Type.Results.List[0].Type)
		}
	}
	return typeRef{}, false
}
