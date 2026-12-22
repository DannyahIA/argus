# Argus v4 validation

Local validation package prepared 2026-12-22. Nothing was committed or published; commits and push are yours, from your machine, under your authorship.

## What changed in v4

- Own stdlib-only parse engine (`internal/parse`), TypeScript grammar first (`.ts`/`.tsx`), CST with positions and error recovery. No new dependencies: `go.mod` is unchanged.
- TypeScript in the same graph as Go: relative imports resolved (including `index.ts` and ESM `./store.js` -> `store.ts`), symbols, calls, `graph`/`impact`/`review` on TS and mixed repos.
- Deterministic findings as the review: secret scan plus graph rules (import cycle, high coupling, hub file, unused export), each with evidence, file, line and severity.
- The LLM is only the narrator: it receives numbered findings and a graph summary, never source code, and narration citing a file/line outside the findings is rejected. Without an LLM, the deterministic report is complete.

Vision: Argus is the senior reviewer; the AI only turns its findings into human text.

## Validate

```bash
go test ./...
go vet ./...
go build -o argus ./cmd/argus
./argus review . --no-llm
./argus graph examples/typescript
./argus impact examples/typescript formatPrice
./argus review examples/typescript --no-llm
```

Expected on the TypeScript fixture: graph with 3 packages, 3 files, 7 symbols, 21 edges; `impact formatPrice` reaches Cart directly and main transitively; review exits 0 with only an info finding about the missing README in the fixture.

Then the real narration test, which was not exercised in the build environment:

```bash
./argus review examples/typescript --ollama
```

Check that the narrative only mentions findings from the deterministic list. If the model invents a file or line, the narration should be rejected and the deterministic report shown instead.

## Before committing

This local clone mixes uncommitted v2/v3 work with v4. Sync with GitHub `main` first, then commit under your authorship. Suggested commit:

```text
feat: v4 — own parse engine, TypeScript, deterministic findings, LLM narrator

- Stdlib-only parse engine with a TypeScript grammar, CST and error recovery
- TypeScript symbols, imports and calls in the same graph as Go
- Graph rules as findings: cycles, coupling, hubs, unused exports
- LLM receives findings, never source; invented citations are rejected
```

## Known limits

- TypeScript call resolution is heuristic by name, no type checker, same as Go.
- JSX components do not become calls; namespaces and `declare module` are skipped without breaking.
- `unused-export` is deliberately conservative: common library exports are public API and are not flagged.
