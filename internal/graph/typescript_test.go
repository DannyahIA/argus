package graph

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTS(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBuildTypeScript(t *testing.T) {
	root := t.TempDir()
	writeTS(t, root, "src/store/index.ts", `
export interface Product { id: string }
export class Store {
  add(p: Product): void { validate(p); }
  total(): number { return 0; }
}
function validate(p: Product): void {}
export const formatPrice = (v: number): string => String(v);
`)
	writeTS(t, root, "src/cart.tsx", `
import { Store, formatPrice } from "./store";
export const Cart = ({ store }: { store: Store }) => {
  return <p>{formatPrice(store.total())}</p>;
};
`)
	writeTS(t, root, "src/main.ts", `
import { Store } from "./store/index.js";
import { Cart } from "./cart";
export function main(): void {
  const store = new Store();
  store.add({ id: "x" });
  Cart({ store });
}
`)
	g, err := Build(root)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Node{}
	for _, n := range g.Nodes {
		if n.Language == "typescript" && n.Kind != KindFile && n.Kind != KindPackage {
			byName[n.Name] = n
		}
	}
	for _, want := range []string{"Product", "Store", "Store.add", "Store.total", "formatPrice", "Cart", "main"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("missing TS symbol %q; have %v", want, byName)
		}
	}
	if !byName["Store"].Exported || !byName["Cart"].Exported {
		t.Errorf("exported flags wrong: %+v %+v", byName["Store"], byName["Cart"])
	}
	// Import edges file -> file, including index.ts resolution.
	imports := 0
	for _, e := range g.Edges {
		if e.Kind == EdgeImports {
			imports++
		}
	}
	if imports == 0 {
		t.Error("no TS import edges")
	}
	// Impact: who depends on formatPrice / Store.add.
	imp, _, err := g.ImpactOf("formatPrice", 2)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range imp.Direct {
		if d.Name == "Cart" {
			found = true
		}
	}
	if !found {
		t.Errorf("Cart should depend on formatPrice, direct=%v", imp.Direct)
	}
	imp2, _, err := g.ImpactOf("Store.add", 1)
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, d := range imp2.Direct {
		if d.Name == "main" {
			found = true
		}
	}
	if !found {
		t.Errorf("main should depend on Store.add, direct=%v", imp2.Direct)
	}
}

func TestBuildMixedGoAndTS(t *testing.T) {
	root := t.TempDir()
	writeTS(t, root, "go.mod", "module example.com/mixed\n\ngo 1.23\n")
	writeTS(t, root, "main.go", "package main\n\nfunc main() { helper() }\nfunc helper() {}\n")
	writeTS(t, root, "web/app.ts", "export function boot(): void { start(); }\nfunction start(): void {}\n")
	g, err := Build(root)
	if err != nil {
		t.Fatal(err)
	}
	langs := map[string]int{}
	for _, n := range g.Nodes {
		if n.Kind == KindFile {
			langs[n.Language]++
		}
	}
	if langs["go"] != 1 || langs["typescript"] != 1 {
		t.Errorf("mixed files wrong: %v summary=%s", langs, g.Summary())
	}
	if _, _, err := g.ImpactOf("boot", 1); err != nil {
		t.Errorf("impact boot: %v", err)
	}
	if _, _, err := g.ImpactOf("helper", 1); err != nil {
		t.Errorf("impact helper: %v", err)
	}
}
