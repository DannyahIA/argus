package typescript

import (
	"fmt"
	"strings"
	"testing"

	"github.com/DannyahIA/argus/internal/parse"
)

// dump renders a tree for failure messages.
func dump(n *parse.Node, depth int, sb *strings.Builder) {
	fmt.Fprintf(sb, "%s%s %q %d:%d-%d %v\n",
		strings.Repeat("  ", depth), n.Kind, n.Name, n.Line, n.Column, n.EndLine, n.Attrs)
	for _, c := range n.Children {
		dump(c, depth+1, sb)
	}
}

func dumpTree(root *parse.Node) string {
	var sb strings.Builder
	dump(root, 0, &sb)
	return sb.String()
}

func names(nodes []*parse.Node) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.Name
	}
	return out
}

func eq(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func one(t *testing.T, root *parse.Node, kind, name string) *parse.Node {
	t.Helper()
	for _, n := range parse.Query(root, kind) {
		if n.Name == name {
			return n
		}
	}
	t.Fatalf("no %s node named %q in:\n%s", kind, name, dumpTree(root))
	return nil
}

func TestImports(t *testing.T) {
	src := `
import React from 'react';
import { useState, useEffect as fx } from "react";
import Default, { named } from './mod';
import * as ns from './ns';
import type { Config } from './config';
import './side-effect';
import type DefaultType from './types';
`
	root := Parse(src, false)
	imports := parse.Query(root, "import")
	if len(imports) != 7 {
		t.Fatalf("got %d imports, want 7:\n%s", len(imports), dumpTree(root))
	}
	checks := []struct {
		source, names, def, ns, typeOnly string
	}{
		{"react", "", "React", "", ""},
		{"react", "useState,useEffect as fx", "", "", ""},
		{"./mod", "named", "Default", "", ""},
		{"./ns", "", "", "ns", ""},
		{"./config", "Config", "", "", "true"},
		{"./side-effect", "", "", "", ""},
		{"./types", "", "DefaultType", "", "true"},
	}
	for i, c := range checks {
		a := imports[i].Attrs
		if a["source"] != c.source || a["names"] != c.names || a["default"] != c.def ||
			a["namespace"] != c.ns || a["type_only"] != c.typeOnly {
			t.Errorf("import %d attrs = %v, want source=%q names=%q default=%q namespace=%q type_only=%q",
				i, a, c.source, c.names, c.def, c.ns, c.typeOnly)
		}
	}
}

func TestExports(t *testing.T) {
	src := `
export function foo() {}
export const bar = 1;
export { foo as renamed, bar };
export { thing } from './other';
export * from './all';
export * as bundle from './bundle';
export default class Widget {}
const local = 2;
export { local as default };
`
	root := Parse(src, false)
	var got []string
	for _, e := range parse.Query(root, "export") {
		got = append(got, e.Name+"<"+e.Attrs["source"]+">")
	}
	eq(t, "exports", got, []string{
		"foo<>", "bar<>", "renamed<>", "bar<>", "thing<./other>",
		"*<./all>", "bundle<./bundle>", "default<>", "default<>",
	})
	if fn := one(t, root, "function", "foo"); fn.Attrs["exported"] != "true" {
		t.Errorf("foo exported attr = %q", fn.Attrs["exported"])
	}
	if v := one(t, root, "variable", "bar"); v.Attrs["exported"] != "true" {
		t.Errorf("bar exported attr = %q", v.Attrs["exported"])
	}
	if cls := one(t, root, "class", "Widget"); cls.Attrs["exported"] != "true" {
		t.Errorf("Widget exported attr = %q", cls.Attrs["exported"])
	}
	if v := one(t, root, "variable", "local"); v.Attrs["exported"] == "true" {
		t.Errorf("local should not be marked exported")
	}
}

func TestDeclarations(t *testing.T) {
	src := `
export interface User { id: string; greet(): void; }
export type ID = string | number;
type Pair<T> = [T, T];
export enum Color { Red, Green = 2, Blue }
export class Service extends Base implements Runner {
  private count = 0;
  constructor(private repo: Repo) { super(); }
  async run(input: string): Promise<void> { await this.repo.save(input); }
  get size(): number { return this.count; }
  set size(v: number) { this.count = v; }
  static create(): Service { return new Service(makeRepo()); }
  handler = () => { this.run('x'); };
}
export async function load<T>(id: T): Promise<User> { return fetchUser(id); }
function helper() { return 1; }
`
	root := Parse(src, false)
	one(t, root, "interface", "User")
	one(t, root, "type_alias", "ID")
	one(t, root, "type_alias", "Pair")
	one(t, root, "enum", "Color")
	cls := one(t, root, "class", "Service")
	var methods []string
	for _, c := range cls.Children {
		if c.Kind == "method" {
			methods = append(methods, c.Name)
		}
	}
	eq(t, "methods", methods, []string{"constructor", "run", "get", "set", "create", "handler"})
	getter := one(t, root, "method", "get")
	if getter.Attrs["property"] != "size" {
		t.Errorf("getter property = %q, want size", getter.Attrs["property"])
	}
	create := one(t, root, "method", "create")
	if create.Attrs["static"] != "true" {
		t.Errorf("create static attr = %q", create.Attrs["static"])
	}
	load := one(t, root, "function", "load")
	if load.Attrs["exported"] != "true" || load.Attrs["async"] != "true" {
		t.Errorf("load attrs = %v", load.Attrs)
	}
	one(t, root, "function", "helper")
	// Interface method signatures are not methods of anything.
	for _, m := range parse.Query(root, "method") {
		if m.Name == "greet" {
			t.Errorf("interface member greet leaked as method")
		}
	}
}

func TestArrowConstExported(t *testing.T) {
	src := `
export const add = (a: number, b: number): number => a + b;
const log = (msg: string) => { console.log(msg); };
export const fetchAll = async () => { return api.get('/all'); };
const inc = x => x + 1;
`
	root := Parse(src, false)
	v := one(t, root, "variable", "add")
	if v.Attrs["exported"] != "true" {
		t.Errorf("add variable exported = %q", v.Attrs["exported"])
	}
	if len(v.Children) != 1 || v.Children[0].Kind != "arrow_function" || v.Children[0].Name != "add" {
		t.Errorf("add children = %v, want one arrow_function named add\n%s", v.Children, dumpTree(root))
	}
	log := one(t, root, "variable", "log")
	if len(log.Children) != 1 || log.Children[0].Kind != "arrow_function" {
		t.Fatalf("log children wrong:\n%s", dumpTree(root))
	}
	call := one(t, root, "call", "log")
	if call.Attrs["receiver"] != "console" {
		t.Errorf("console.log receiver = %q", call.Attrs["receiver"])
	}
	fetchAll := one(t, root, "variable", "fetchAll")
	if len(fetchAll.Children) != 1 || fetchAll.Children[0].Attrs["async"] != "true" {
		t.Errorf("fetchAll arrow async missing:\n%s", dumpTree(root))
	}
	one(t, root, "arrow_function", "inc")
}

func TestCallsNestedAndNew(t *testing.T) {
	src := `
function main() {
  const result = outer(inner(1), obj.method(deep()));
  const svc = new Service(new Repo());
  const chained = builder().step().finish();
  obj?.maybe?.();
  const el = document.getElementById('app');
}
topLevel();
ns.util.run();
`
	root := Parse(src, false)
	main := one(t, root, "function", "main")
	// Calls inside main are descendants of main.
	var inMain []string
	main.Walk(func(n *parse.Node) {
		if n.Kind == "call" {
			inMain = append(inMain, n.Name)
		}
	})
	eq(t, "calls in main", inMain, []string{
		"outer", "inner", "method", "deep", "Service", "Repo",
		"builder", "step", "finish", "maybe", "getElementById",
	})
	outer := one(t, root, "call", "outer")
	var outerChildren []string
	for _, c := range outer.Children {
		outerChildren = append(outerChildren, c.Name)
	}
	eq(t, "outer children", outerChildren, []string{"inner", "method"})
	method := one(t, root, "call", "method")
	if method.Attrs["receiver"] != "obj" {
		t.Errorf("method receiver = %q", method.Attrs["receiver"])
	}
	svc := one(t, root, "call", "Service")
	if svc.Attrs["new"] != "true" {
		t.Errorf("new Service attrs = %v", svc.Attrs)
	}
	if len(svc.Children) != 1 || svc.Children[0].Name != "Repo" || svc.Children[0].Attrs["new"] != "true" {
		t.Errorf("new Service children wrong:\n%s", dumpTree(root))
	}
	run := one(t, root, "call", "run")
	if run.Attrs["receiver"] != "ns.util" {
		t.Errorf("ns.util.run receiver = %q, want ns.util", run.Attrs["receiver"])
	}
	// Top-level calls are descendants of program, not of main.
	top := one(t, root, "call", "topLevel")
	found := false
	for _, c := range root.Children {
		if c == top {
			found = true
		}
	}
	if !found {
		t.Errorf("topLevel call is not a direct child of program:\n%s", dumpTree(root))
	}
}

func TestGenericsAndComplexTypes(t *testing.T) {
	src := `
function identity<T>(x: T): T { return x; }
class Box<T extends object = {}> {
  private items: Array<T> = [];
  private index: Map<string, number> = new Map();
  get(key: string): T | undefined { return this.items[0]; }
}
type Handler = (req: Request, opts?: { retries: number }) => Promise<Response | null>;
type Nested = Map<string, Array<[number, string]>>;
type Cond<T> = T extends string ? 'text' : 'other';
type Obj = { a: string; b?: number[]; [key: string]: unknown };
const value = identity<string>('hi');
const pair = new Box<User>();
const casted = input as unknown as string;
const maybe = data as { id: string } | null;
`
	root := Parse(src, false)
	if errs := parse.Query(root, "error"); len(errs) != 0 {
		t.Errorf("unexpected errors:\n%s", dumpTree(root))
	}
	one(t, root, "function", "identity")
	one(t, root, "class", "Box")
	one(t, root, "type_alias", "Handler")
	one(t, root, "type_alias", "Cond")
	call := one(t, root, "call", "identity")
	if call.Name != "identity" {
		t.Errorf("generic call name = %q", call.Name)
	}
	box := one(t, root, "call", "Box")
	if box.Attrs["new"] != "true" {
		t.Errorf("new Box<User> attrs = %v", box.Attrs)
	}
}

func TestDecorators(t *testing.T) {
	src := `
@Injectable()
export class ApiService {
  @Get('/users')
  list() { return this.repo.all(); }

  @Column({ type: 'varchar' })
  name: string;
}
`
	root := Parse(src, false)
	cls := one(t, root, "class", "ApiService")
	var childKinds []string
	for _, c := range cls.Children {
		childKinds = append(childKinds, c.Kind+":"+c.Name)
	}
	// Decorator call is a child of the class, before its methods.
	// The @Column decorator on a plain field has no field node to
	// attach to, so its call sits directly under the class.
	eq(t, "class children", childKinds, []string{"call:Injectable", "method:list", "call:Column"})
	list := one(t, root, "method", "list")
	if len(list.Children) == 0 || list.Children[0].Name != "Get" {
		t.Errorf("method decorator missing:\n%s", dumpTree(root))
	}
}

func TestTemplateLiteralAndRegex(t *testing.T) {
	src := `
function greet(name: string): string {
  const msg = ` + "`hello ${name}, you have ${count()} messages ${`nested ${inner()}`}`" + `;
  const ok = /^[a-z]+$/i.test(name);
  const ratio = total / count2 / 2;
  return msg;
}
const tagged = sql` + "`select * from ${table()}`" + `;
`
	root := Parse(src, false)
	if errs := parse.Query(root, "error"); len(errs) != 0 {
		t.Errorf("unexpected errors:\n%s", dumpTree(root))
	}
	one(t, root, "call", "count")
	one(t, root, "call", "inner")
	one(t, root, "call", "test")
	tag := one(t, root, "call", "sql")
	if len(tag.Children) != 1 || tag.Children[0].Name != "table" {
		t.Errorf("tagged template children wrong:\n%s", dumpTree(root))
	}
}

func TestJSX(t *testing.T) {
	src := `
import React from 'react';
export function App({ user }: Props) {
  const items = getItems();
  return (
    <div className="app" onClick={() => handleClick(user.id)}>
      <Header title={formatTitle(user)} />
      {items.map((item) => <span key={item.id}>{renderItem(item)}</span>)}
      <p>Don't panic / it's fine</p>
      <>
        <Footer year={2026} />
      </>
      {user ? <Profile user={user} /> : <Login onLogin={login} />}
    </div>
  );
}
const generic = <T,>(x: T): T => x;
`
	root := Parse(src, true)
	if errs := parse.Query(root, "error"); len(errs) != 0 {
		t.Errorf("unexpected errors:\n%s", dumpTree(root))
	}
	app := one(t, root, "function", "App")
	var calls []string
	app.Walk(func(n *parse.Node) {
		if n.Kind == "call" {
			calls = append(calls, n.Name)
		}
	})
	eq(t, "calls in App", calls, []string{
		"getItems", "handleClick", "formatTitle", "map", "renderItem",
	})
	one(t, root, "arrow_function", "generic")
}

func TestBrokenCodeRecovers(t *testing.T) {
	src := `
const broken = ;
function ok() { return helper(); }
@@@ nonsense tokens here;
foo();
class After {
  method() { bar(); }
}
`
	root := Parse(src, false)
	if errs := parse.Query(root, "error"); len(errs) == 0 {
		t.Errorf("expected error nodes:\n%s", dumpTree(root))
	}
	one(t, root, "function", "ok")
	one(t, root, "call", "helper")
	one(t, root, "call", "foo")
	one(t, root, "class", "After")
	one(t, root, "call", "bar")
}

func TestPositions(t *testing.T) {
	src := "import x from './x';\n\nexport function main() {\n  return helper();\n}\n"
	root := Parse(src, false)
	imp := parse.Query(root, "import")[0]
	if imp.Line != 1 || imp.Column != 1 {
		t.Errorf("import at %d:%d, want 1:1", imp.Line, imp.Column)
	}
	fn := one(t, root, "function", "main")
	if fn.Line != 3 || fn.Column != 8 {
		t.Errorf("main at %d:%d, want 3:8", fn.Line, fn.Column)
	}
	if fn.EndLine != 5 {
		t.Errorf("main EndLine = %d, want 5", fn.EndLine)
	}
	call := one(t, root, "call", "helper")
	// A call's position is its callee's first token.
	if call.Line != 4 || call.Column != 10 {
		t.Errorf("helper call at %d:%d, want 4:10", call.Line, call.Column)
	}
	if root.Kind != "program" || root.EndLine != 5 {
		t.Errorf("program = %s end %d, want program end 5", root.Kind, root.EndLine)
	}
}

func TestControlFlowAndDestructuring(t *testing.T) {
	src := `
function process({ id, name: label, ...rest }: Input, [first, second]: string[]) {
  const { data, error } = await fetchData(id);
  let total = 0;
  for (const item of data.items) { total += price(item); }
  for (let i = 0; i < 10; i++) { tick(i); }
  for (const key in rest) { log(key); }
  if (error) { throw new Error(label); } else if (total > 0) { save(total); }
  while (poll()) { wait(); }
  try { risky(); } catch (e) { report(e); } finally { cleanup(); }
  switch (first) { case 'a': handleA(); break; default: handleOther(); }
  const value = data?.nested?.value ?? fallback();
  const copy = { ...data, extra: compute() };
  const list = [...data.items, last()];
  return value;
}
`
	root := Parse(src, false)
	if errs := parse.Query(root, "error"); len(errs) != 0 {
		t.Errorf("unexpected errors:\n%s", dumpTree(root))
	}
	for _, name := range []string{
		"fetchData", "price", "tick", "log", "Error", "save", "poll",
		"wait", "risky", "report", "cleanup", "handleA", "handleOther",
		"fallback", "compute", "last",
	} {
		one(t, root, "call", name)
	}
	one(t, root, "variable", "data")
	one(t, root, "variable", "error")
	one(t, root, "variable", "item")
	one(t, root, "variable", "total")
}

func TestNamespaceAndDeclareSkipped(t *testing.T) {
	src := `
declare module 'legacy' {
  export function old(): void;
}
namespace Internal {
  export const value = compute();
}
declare const VERSION: string;
declare function external(x: number): void;
export function real() { external(1); }
`
	root := Parse(src, false)
	if errs := parse.Query(root, "error"); len(errs) != 0 {
		t.Errorf("unexpected errors:\n%s", dumpTree(root))
	}
	one(t, root, "function", "real")
	one(t, root, "call", "external")
	// Skipped bodies produce no declarations.
	for _, fn := range parse.Query(root, "function") {
		if fn.Name == "old" {
			t.Errorf("declare module body leaked function old")
		}
	}
	if v := one(t, root, "variable", "VERSION"); v.Attrs["declare"] != "true" {
		t.Errorf("VERSION declare attr = %q", v.Attrs["declare"])
	}
}

func TestCommentsAndStrings(t *testing.T) {
	src := `
// function fake() {}
/* class AlsoFake { method() { nope(); } } */
const s = "function notReal() { alsoNope(); }";
const t = 'it\'s fine';
function real() { /* inner */ return yes(); } // trailing
`
	root := Parse(src, false)
	eq(t, "functions", names(parse.Query(root, "function")), []string{"real"})
	eq(t, "calls", names(parse.Query(root, "call")), []string{"yes"})
	if got := parse.Query(root, "class"); len(got) != 0 {
		t.Errorf("commented class leaked:\n%s", dumpTree(root))
	}
}

func TestObjectLiteralMethods(t *testing.T) {
	src := `
const api = {
  base: '/v1',
  get(path: string) { return request(this.base + path); },
  async post(path: string, body: unknown) { return send(path, body); },
  handler: () => { ping(); },
};
api.get('/users');
`
	root := Parse(src, false)
	if errs := parse.Query(root, "error"); len(errs) != 0 {
		t.Errorf("unexpected errors:\n%s", dumpTree(root))
	}
	one(t, root, "function", "get")
	one(t, root, "function", "post")
	one(t, root, "arrow_function", "handler")
	one(t, root, "call", "request")
	call := one(t, root, "call", "get")
	if call.Attrs["receiver"] != "api" {
		t.Errorf("api.get receiver = %q", call.Attrs["receiver"])
	}
}

func TestNeverPanicsOnGarbage(t *testing.T) {
	inputs := []string{
		"", " ", "\x00\x01\xff", "}}}}", "((((", "function", "class {",
		"const = = =", "`unterminated ${", "'unterminated", "/* open",
		"import { from", "export default", "<div>", "a ? b", "x =>",
		strings.Repeat("(", 5000), strings.Repeat("{", 5000),
		strings.Repeat("a+", 5000), strings.Repeat("<div>", 500),
		"const x = " + strings.Repeat("f(", 2000),
		"\xef\xbb\xbfconst bom = 1;",
	}
	for _, src := range inputs {
		for _, tsx := range []bool{false, true} {
			root := Parse(src, tsx)
			if root == nil || root.Kind != "program" {
				t.Errorf("Parse(%q, %v) root = %+v", src, tsx, root)
			}
		}
	}
}

// FuzzParse guards the "never panics, never hangs" contract. The
// seed corpus runs under plain go test; go test -fuzz explores more.
func FuzzParse(f *testing.F) {
	f.Add("export const x = () => foo(bar());", false)
	f.Add("<div>{items.map(render)}</div>", true)
	f.Add("class C<T> extends B<T> { m() { return `x${y()}`; } }", false)
	f.Add("const broken = ; function ok() {}", false)
	f.Fuzz(func(t *testing.T, src string, tsx bool) {
		root := Parse(src, tsx)
		if root == nil || root.Kind != "program" {
			t.Fatalf("bad root for %q", src)
		}
		root.Walk(func(n *parse.Node) {
			if n.Attrs == nil {
				t.Fatalf("nil Attrs on %s %q for input %q", n.Kind, n.Name, src)
			}
		})
	})
}

// TestRealisticSamples parses whole-file samples in the shapes
// real TypeScript code takes and requires zero error nodes.
func TestRealisticSamples(t *testing.T) {
	samples := map[string]string{
		"service": `
import { Injectable, Logger } from '@nestjs/common';
import { Repository } from 'typeorm';
import type { User } from './user.entity';

export interface CreateUserDto { name: string; email: string; roles?: string[]; }

@Injectable()
export class UsersService {
  private readonly logger = new Logger(UsersService.name);
  constructor(private readonly repo: Repository<User>) {}

  async create(dto: CreateUserDto): Promise<User> {
    const existing = await this.repo.findOne({ where: { email: dto.email } });
    if (existing) throw new ConflictException('email taken');
    const user = this.repo.create({ ...dto, roles: dto.roles ?? ['user'] });
    const saved = await this.repo.save(user);
    this.logger.log('created ' + saved.id);
    return saved;
  }

  async findAll(page = 1, limit = 20): Promise<User[]> {
    return this.repo.find({ skip: (page - 1) * limit, take: limit, order: { name: 'ASC' } });
  }
}
`,
		"react": `
import { useState, useEffect, useCallback } from 'react';
import { fetchUsers } from './api';

export function UserList({ filter }: { filter: string }) {
  const [users, setUsers] = useState<User[]>([]);
  const [loading, setLoading] = useState(true);
  const load = useCallback(async () => {
    setLoading(true);
    try { setUsers(await fetchUsers(filter)); }
    catch (e) { console.error(e); }
    finally { setLoading(false); }
  }, [filter]);
  useEffect(() => { load(); }, [load]);
  if (loading) return <Spinner size="lg" />;
  return (
    <ul className="users">
      {users.filter(u => u.active).map(u => (
        <li key={u.id} onClick={() => select(u.id)}>{u.name} ({u.email})</li>
      ))}
    </ul>
  );
}
`,
		"types": `
export type Result<T, E = Error> = { ok: true; value: T } | { ok: false; error: E };
export type DeepReadonly<T> = { readonly [K in keyof T]: DeepReadonly<T[K]> };
export type EventName = 'click' | 'hover' | 'focus';
type Fn = <T>(x: T) => T;
type Ctor = new (...args: any[]) => object;
type Keys = keyof typeof config;
const config = { host: 'localhost', port: 3000 } as const;
export function isString(x: unknown): x is string { return typeof x === 'string'; }
export const assertDefined: <T>(v: T | undefined) => asserts v is T = (v) => {
  if (v === undefined) throw new Error('undefined');
};
`,
		"misc": `
const re = /^(https?):\/\/([^/]+)(\/.*)?$/;
export const parseUrl = (s: string) => {
  const m = s.match(re);
  return m ? { protocol: m[1], host: m[2], path: m[3] ?? '/' } : null;
};
class Counter {
  #count = 0;
  static instances = 0;
  static { Counter.instances = loadInitial(); }
  increment() { this.#count++; return this.#count; }
  get value() { return this.#count; }
  *range() { for (let i = 0; i < this.#count; i++) yield i; }
  async *stream() { yield await fetchNext(); }
}
const { a: renamed = defaultA(), ...rest } = getConfig();
let x = 1, y = 2;
[x, y] = [y, x];
label: for (const row of matrix) { for (const cell of row) { if (cell < 0) continue label; process(cell); } }
const big = 1_000_000n;
const hex = 0xff;
const sci = 1.5e-10;
void sideEffect();
delete obj.prop;
const t = typeof value === 'string' ? value.length : 0;
`,
		"overloads": `
export function format(x: string): string;
export function format(x: number, digits: number): string;
export function format(x: string | number, digits = 2): string {
  return typeof x === 'string' ? x.trim() : x.toFixed(digits);
}
abstract class Shape { abstract area(): number; describe() { return 'area=' + this.area(); } }
class Circle extends Shape { constructor(private r: number) { super(); } area() { return Math.PI * this.r ** 2; } }
`,
	}
	for name, src := range samples {
		root := Parse(src, name == "react")
		if errs := parse.Query(root, "error"); len(errs) != 0 {
			t.Errorf("%s: %d error nodes:\n%s", name, len(errs), dumpTree(root))
		}
	}
}

func TestMoreModuleForms(t *testing.T) {
	src := `
import React = require('react');
export type { Config } from './config';
export type * from './types';
const handler = function named() { inner(); };
const anon = function () { inner(); };
export default handler;
a(), b();
`
	root := Parse(src, false)
	if errs := parse.Query(root, "error"); len(errs) != 0 {
		t.Errorf("unexpected errors:\n%s", dumpTree(root))
	}
	imp := parse.Query(root, "import")[0]
	if imp.Attrs["default"] != "React" || imp.Attrs["source"] != "react" {
		t.Errorf("import-equals attrs = %v", imp.Attrs)
	}
	var typeExports []string
	for _, e := range parse.Query(root, "export") {
		if e.Attrs["type_only"] == "true" {
			typeExports = append(typeExports, e.Name+"<"+e.Attrs["source"]+">")
		}
	}
	eq(t, "type re-exports", typeExports, []string{"Config<./config>", "*<./types>"})
	one(t, root, "function", "named")
	// Anonymous function expression takes the variable's name.
	anon := one(t, root, "variable", "anon")
	if len(anon.Children) != 1 || anon.Children[0].Kind != "function" || anon.Children[0].Name != "anon" {
		t.Errorf("anon children wrong:\n%s", dumpTree(root))
	}
	def := one(t, root, "export", "default")
	if def.Attrs["local"] != "handler" {
		t.Errorf("export default local = %q", def.Attrs["local"])
	}
	one(t, root, "call", "a")
	one(t, root, "call", "b")
}
