# Argus

[![CI](https://github.com/DannyahIA/argus/actions/workflows/ci.yml/badge.svg)](https://github.com/DannyahIA/argus/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.23-00ADD8?logo=go)](https://go.dev)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

**Argus is the reviewer; the LLM is only its narrator.** Point it at a
repository and Argus does the senior-level review itself, deterministically:
static checks (`go vet`, long functions, missing tests, leftover TODOs), a
scan for hardcoded secrets (masked before anything reaches a model), and
graph rules over its own dependency graph — import cycles, coupling, hub
files, unused exports — each finding carrying file, line, severity and
numeric evidence. Only then does an LLM step in, and its job is narrow:
turn those structured findings into the text a senior reviewer would write.
It cannot invent a finding, a file or a line; narration that cites a
location outside the findings list is rejected. No LLM? The deterministic
report is complete on its own.

Argus **never writes to the reviewed repository** itself. `--run-tests` is the
exception to watch: it executes repository code. By default,
network access is the configured LLM provider, plus
whatever the Go toolchain needs to download missing modules.

## Quickstart — under 5 minutes

```bash
# 1. Clone and build (Go 1.23+, zero external dependencies)
git clone https://github.com/DannyahIA/argus.git
cd argus
go build -o argus ./cmd/argus

# 2. Review a repository (static checks only — no LLM needed)
./argus review ./some-project --no-llm

# 3. With an LLM (Ollama, local and free)
ollama pull qwen2.5-coder:7b
./argus review ./some-project --out review.md

# 4. Inspect the dependency graph (and the context a review would select)
./argus graph ./some-project
./argus graph ./some-project --format dot --out graph.dot   # Graphviz DOT

# 5. Blast radius of changing one symbol
./argus impact ./some-project Store.Get
```

No LLM running? Argus still completes the review with the static findings
and tells you exactly how to start one. See [Providers](#providers).

## Example output

Reviewing the deliberately flawed demo project in `examples/demo`
(`./argus review examples/demo --no-llm`):

```markdown
# Argus Code Review — examples/demo

- **Generated:** 2026-12-13 12:33 UTC
- **Provider:** static-only
- **Files scanned:** 2 (0 skipped)
- **Graph:** 1 local package (+2 external), 2 files, 6 symbols, 16 edges
- **Findings:** 0 critical, 1 warning, 4 info

## Warning

- **main.go:18** `[long-function]` Function process is 62 lines long (over 50)
  - Suggestion: Consider splitting it into smaller functions with a single responsibility.

## Info

- **README.md** `[missing-readme]` Repository has no README.md
  - Suggestion: Add a README explaining what the project does and how to run it.
- **main.go** `[missing-test]` Package has no test files
  - Suggestion: Add a main_test.go covering the main paths.
- **main.go:17** `[todo]` TODO marker left in code
  - Suggestion: Resolve it or track it as an issue so it does not rot.
- **store.go** `[missing-test]` Package has no test files
  - Suggestion: Add a store_test.go covering the main paths.
```

Exit code is `1` when static checks find something critical (LLM findings are
advisory), `2` on usage errors, `0` otherwise — so the
command can gate a CI pipeline.

## How it works

```mermaid
flowchart LR
    CLI[cmd/argus] --> SCAN[scan: collect files]
    SCAN --> STATIC[static checks]
    STATIC --> GO[go vet / opt-in go test]
    GO --> GRAPH[graph: dependency graph + context selection]
    GRAPH --> LLM[LLM provider]
    LLM --> REPORT[review: Markdown report]
    STATIC --> REPORT
```

| Stage | What it does | Package |
|---|---|---|
| Collect | Walks the repo, skips `.git`, `vendor`, `node_modules`; reads code files up to 256 KiB | `internal/scan` |
| Static checks | TODO/FIXME markers (Go comments only, via AST), long functions (>50 lines), files without tests (per-package), files >500 lines, missing README, `gofmt` | `internal/scan` |
| Secret scan | Hardcoded API keys/tokens (known prefixes), private keys, connection strings with credentials, JWTs, high-entropy values on suspiciously named variables; also covers `.env`/YAML/JSON/TOML config. Critical findings, values never printed and masked before the LLM pass | `internal/secrets` |
| Go toolchain | `go build -o /dev/null` and `go vet ./...`; `go test -json ./...` only with `--run-tests`, because it executes repository code. Credential-looking env vars are removed (not a sandbox) | `internal/scan` |
| Dependency graph | Parses Go sources with `go/ast`; nodes are packages, files and symbols, edges are imports, calls and references. Ranks files for the LLM context within a token budget, reports what the budget cut, computes hub centrality, detects import cycles, answers impact queries | `internal/graph` |
| LLM narration | Sends the structured findings plus a graph summary — never source code — and validates the returned prose against the findings list | `internal/llm` |
| Report | Findings sorted by severity, rendered as Markdown, printed to stdout and optionally to `--out` | `internal/review` |

The LLM is a narrator, not an oracle: it cannot add findings, and
narration citing locations outside the findings list is rejected. If the
provider is unreachable, the review still completes with the deterministic
findings and says so in the report.

## Dependency graph and context selection (v2)

Before the LLM pass, Argus builds a dependency graph of the Go code —
think Obsidian's graph view, but for a codebase: **nodes** are packages,
files and symbols (functions, methods, types, vars, consts); **edges**
are containment, imports, calls and references, extracted with
`go/parser` + `go/ast` from the standard library. No type checker is
involved: calls and references are resolved by name within a package,
through import aliases to local packages, and — for method calls —
through receiver, parameter and local-variable types when they can be
read from the syntax. That heuristic is documented in
`internal/graph` and is enough for what the graph is for: ranking
context, not compiling.

The graph then selects what the model sees. Files with static findings
seed the ranking (weighted by severity); their neighbours — what they
call, what calls them, same package, imported local packages — rank
next, followed by entry points and well-connected files. Selection is
greedy within a **token budget** (estimated at ~4 chars/token), with
defaults sized for weak systems and small local models:

| Setting | Default | Flag |
|---|---|---|
| Context budget | ~3,000 tokens (15% reserved for the graph summary) | `--context-tokens` |
| Files sent | at most 5 | `--context-files` |
| Per file | at most 3,000 chars, truncated | — |

A compact graph summary (packages, entry points, selected files with
reasons, key connections; capped at ~1,200 chars) travels with the
excerpts, so the model knows how the pieces connect. `--no-graph`
restores the v1 excerpt heuristic; non-Go repositories fall back to it
automatically.

Inspect the graph directly:

```bash
argus graph ./my-project                          # summary + selection preview
argus graph ./my-project --seeds main.go          # rank around specific files
argus graph ./my-project --format json            # nodes, edges, selection
argus graph ./my-project --format dot --out g.dot # Graphviz DOT picture
```

Go was the only language the graph understood in v2/v3. TypeScript joined
in v4 — see below.

## Secret scan, context transparency, graph elevation (v3)

**Secrets never reach the model.** Before the LLM pass, a deterministic,
no-LLM scan hunts for hardcoded sensitive values in source and config
files (`.env`, YAML, JSON, TOML, INI, PEM/key files): known credential
formats (API keys, GitHub/GitLab/Slack/Google/AWS/Stripe/SendGrid/npm
tokens, JWTs, private-key blocks), connection strings with embedded
passwords, and high-entropy strings assigned to suspiciously named
variables (`password`, `api_key`, `token`, ...). Findings are
**critical**, reported by kind and location with a masked preview —
never the value — and detected values are replaced with
`[REDACTED:<kind>]` in every excerpt sent to the provider. A review tool
should never ship your secrets to a model API in order to tell you that
you hardcoded them. Obvious placeholders (`your-api-key-here`,
`changeme`, test fixtures) and environment lookups do not fire.
Neither do names that merely contain a keyword (`author` is not
`auth`) or hold a digest (`passwordHash`). Symlinked files are never
followed out of the reviewed tree. `--no-secrets` disables the scan
and the masking.

**The blind spot is explicit.** A fixed context budget has a sharp edge:
a call just past the cut is not deprioritised, it is invisible to the
model. So the report now lists the relevant files the budget cut —
ranked, with scores and the limit that excluded them — and the model
itself is told its context is partial. Raise `--context-tokens` when
your model can take more.

**The graph answers questions.** `argus graph` now ranks **hub symbols
and packages** by centrality (degree, split in/out) — the load-bearing
code where change radiates from — and hub files earn a small boost in
context selection. Import cycles between local packages are reported in
the graph output and as review warnings. And a new command gives the
blast radius of a change:

```bash
argus impact ./my-project Store.Get            # who depends on it, transitively
argus impact ./my-project Store.Get --depth 2 --format json
```

## Own parse engine, TypeScript, LLM as narrator (v4)

**Argus built its own tree-sitter.** Multi-language support usually means
importing tree-sitter and giving up the stdlib-only identity. Argus instead
ships its own parse engine (`internal/parse`), stdlib-only: a table-driven
lexer, a recursive-descent/Pratt parser, a concrete syntax tree with node
kinds and line/column positions, error recovery that produces `error` nodes
and resynchronizes instead of dying, and simple queries by node kind. No
incremental reparsing, no GLR, no grammar DSL — the parts a reviewer needs,
none of the editor machinery it does not.

**TypeScript is the first grammar** (`.ts`/`.tsx`): imports (default, named,
alias, namespace, type-only, side-effect, re-exports), exports, functions,
classes and methods, interfaces, type aliases, enums, arrow functions and
calls — tolerant of generics, decorators, template literals, JSX, optional
chaining and broken code, which it skips without crashing. TS files fold
into the same dependency graph as Go: relative imports resolve to files
(including `index.ts` and ESM `./store.js` specifiers), calls resolve
through imports and within the file, and `argus graph`, `argus impact` and
`argus review --no-llm` work on TypeScript and mixed Go+TS trees. Resolution
is heuristic, exactly like the Go side: no type checker, and the report
says so. A runnable fixture lives in `examples/typescript`.

**The findings are the review.** Graph rules now emit deterministic
findings with evidence: import cycles (warning, with the concrete cycle),
high coupling (fan-out at least 8 and at least 3x the local median),
hub files (degree at least 20 and at least 4x the median, info), and
unused exports (info, heuristic, only where confidence is high: `main` and
`internal/` packages, never methods, suppressed entirely when a file failed
to parse). Thresholds are named constants with the reasoning next to them;
a uniformly dense codebase produces no outliers and therefore no noise.

**The LLM narrates, it does not review.** The model receives the numbered
findings and a graph summary — never source excerpts — under hard rules:
narrate only the list, invent nothing, keep severities, base recommendations
on each finding's suggestion. The returned text is validated: any
`path:line` citation outside the findings rejects the narration and the
report falls back to the deterministic findings alone. Secrets therefore
never reach a model in v4, masked or otherwise, because code no longer
does.

Declared limits of v4: no Python/Rust/other grammars yet, no incremental
parsing, no automatic PR review, JSX components do not become call nodes,
and TypeScript type annotations are consumed, not checked.

## Providers

| Provider | Command | Setup |
|---|---|---|
| Ollama (default) | `--provider ollama --model qwen2.5-coder:7b` | `ollama serve`, then `ollama pull qwen2.5-coder:7b`. Host via `OLLAMA_HOST` (default `http://localhost:11434`). |
| Gemini | `--provider gemini` | Export `GEMINI_API_KEY` (get one at https://aistudio.google.com/apikey). Default model `gemini-2.0-flash`. |

Argus sizes Ollama’s `num_ctx` from the prompt (8k minimum); set `OLLAMA_NUM_CTX` to override it.

To add a provider, implement the `llm.Provider` interface plus a
`Complete(ctx, prompt)` round trip for narration — nothing else in the
codebase changes.

## Flags

```
argus review <path-to-repo> [flags]

  --provider ollama|gemini   LLM provider (default "ollama")
  --model <name>             model name (defaults per provider)
  --out <file>               also write the Markdown report to this file
  --no-llm                   static checks only, no LLM call
  --run-tests                also run go test (executes repository code)
  --no-secrets               skip the hardcoded-secret scan and masking
  --context-tokens <n>       LLM context budget in estimated tokens (default 3000)
  --context-files <n>        max files sent to the LLM (default 5)
  --no-graph                 skip the dependency graph; v1 excerpt selection

argus graph <path-to-repo> [flags]

  --format text|json|dot     output format (default "text")
  --context-tokens <n>       context budget for the selection preview (default 3000)
  --context-files <n>        max files in the selection preview (default 5)
  --seeds <a.go,b.go>        files to rank the selection around
  --out <file>               also write the graph output to this file

argus impact <path-to-repo> <symbol> [flags]

  --depth <n>                transitive dependent depth (default 3)
  --format text|json         output format (default "text")
```

## Design notes

- **Read-only.** Argus never writes to the reviewed repository. The only
  command it runs by default is `go vet`; `--run-tests` executes repository code.
- **Stdlib only.** Zero external dependencies — `go build` works offline
  and the binary is a single static file.
- **Bounded, graph-selected LLM context.** By default the model
  receives at most 5 files within ~3,000 estimated tokens, ranked by
  the dependency graph around the static findings, plus a compact
  graph summary. Selective context is what makes small local models
  useful; the model sees connections, not the whole repository.
- **Graceful degradation.** No LLM available? You get the static report
  plus a clear note explaining how to start one. No Go toolchain? The
  vet/test checks are skipped, not faked.

## Dogfooding

Argus reviews its own codebase in CI (`.github/workflows/ci.yml` runs
`argus review . --no-llm` on every push). A sample self-review is in
[`docs/sample-report.md`](docs/sample-report.md) — the only findings it
reports are the deliberate flaws in `examples/demo`, which exist
precisely so the tool has something real to find.

## What's next (deliberately out of scope for now)

- More grammars for the parse engine (Python, PHP, Rust), one language
  at a time, on the same engine TypeScript uses
- Reviewing a pull request / git diff instead of a whole repository
- `--diff` mode: only files changed since a base ref
- A `--format json` output option for reviews
- Caching LLM reviews per file hash
- SARIF output for GitHub code scanning

## License

MIT — see [LICENSE](LICENSE).
