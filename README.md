# Argus

[![CI](https://github.com/DannyahIA/argus/actions/workflows/ci.yml/badge.svg)](https://github.com/DannyahIA/argus/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.23-00ADD8?logo=go)](https://go.dev)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

**Argus is an autonomous code review agent.** Point it at a repository and it
reviews the code the way a senior engineer would: deterministic static checks
first (`go vet`, `go test`, long functions, missing tests, leftover TODOs),
then an LLM pass over the most relevant files, and a Markdown report with
findings by severity — each one with file, line, and a concrete suggestion.

It is **read-only by design**: it never modifies the reviewed repository, and
the only network access is the configured LLM provider.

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
```

No LLM running? Argus still completes the review with the static findings
and tells you exactly how to start one. See [Providers](#providers).

## Example output

Reviewing the deliberately flawed demo project in `examples/demo`
(`./argus review examples/demo --no-llm`):

```markdown
# Argus Code Review — examples/demo

- **Generated:** 2026-12-10 19:05 UTC
- **Provider:** static-only
- **Files scanned:** 2 (0 skipped)
- **Findings:** 1 critical, 2 warning, 4 info

## Critical

- `[go-test]` go test failed: FAIL example.com/demo [build failed] # example.com/demo ./main.go:77:2: fmt.Printf format %d has arg "fifty-five" of wrong type string
  - Suggestion: Run `go test ./...` in the repository and fix the failures.

## Warning

- **main.go:18** `[long-function]` Function process is 62 lines long (over 50)
  - Suggestion: Consider splitting it into smaller functions with a single responsibility.
- **main.go:77** `[go-vet]` fmt.Printf format %d has arg "fifty-five" of wrong type string
  - Suggestion: Fix the issue reported by `go vet`.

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

Exit code is `1` when critical findings exist, `0` otherwise — so the
command can gate a CI pipeline.

## How it works

```mermaid
flowchart LR
    CLI[cmd/argus] --> SCAN[scan: collect files]
    SCAN --> STATIC[static checks]
    STATIC --> GO[go vet / go test]
    GO --> LLM[LLM provider]
    LLM --> REPORT[review: Markdown report]
    STATIC --> REPORT
```

| Stage | What it does | Package |
|---|---|---|
| Collect | Walks the repo, skips `.git`, `vendor`, `node_modules`; reads code files up to 256 KiB | `internal/scan` |
| Static checks | TODO/FIXME markers (Go comments only, via AST), long functions (>50 lines), files without tests (per-package), files >500 lines, missing README, `gofmt` | `internal/scan` |
| Go toolchain | `go vet ./...` and `go test -json ./...` (read-only, with timeouts); skipped when Go is not installed | `internal/scan` |
| LLM pass | Sends the files with static findings (truncated, bounded) to the provider; asks for a JSON array of additional findings | `internal/llm` |
| Report | Findings sorted by severity, rendered as Markdown, printed to stdout and optionally to `--out` | `internal/review` |

The LLM is an advisor, not an oracle: its findings are merged with the
deterministic ones and marked `source: llm`. If the provider is unreachable
or returns unparseable output, the review still completes with the static
findings and says so in the report.

## Providers

| Provider | Command | Setup |
|---|---|---|
| Ollama (default) | `--provider ollama --model qwen2.5-coder:7b` | `ollama serve`, then `ollama pull qwen2.5-coder:7b`. Host via `OLLAMA_HOST` (default `http://localhost:11434`). |
| Gemini | `--provider gemini` | Export `GEMINI_API_KEY` (get one at https://aistudio.google.com/apikey). Default model `gemini-2.0-flash`. |

To add a provider, implement the `llm.Provider` interface (one method:
`Review`) — nothing else in the codebase changes.

## Flags

```
argus review <path-to-repo> [flags]

  --provider ollama|gemini   LLM provider (default "ollama")
  --model <name>             model name (defaults per provider)
  --out <file>               also write the Markdown report to this file
  --no-llm                   static checks only, no LLM call
```

## Design notes

- **Read-only.** Argus never writes to the reviewed repository. The only
  commands it runs are `go vet` and `go test`.
- **Stdlib only.** Zero external dependencies — `go build` works offline
  and the binary is a single static file.
- **Bounded LLM context.** The model receives at most 5 files, 3,000
  characters each, 12,000 characters total. It sees context, not the
  whole repository.
- **Graceful degradation.** No LLM available? You get the static report
  plus a clear note explaining how to start one. No Go toolchain? The
  vet/test checks are skipped, not faked.

## Dogfooding

Argus reviews its own codebase in CI (`.github/workflows/ci.yml` runs
`argus review . --no-llm` on every push). A sample self-review is in
[`docs/sample-report.md`](docs/sample-report.md) — the only findings it
reports are the deliberate flaws in `examples/demo`, which exist
precisely so the tool has something real to find.

## What's next (v2, deliberately out of scope for the MVP)

- Reviewing a pull request / git diff instead of a whole repository
- `--diff` mode: only files changed since a base ref
- More languages for the AST checks (TypeScript function length, Python
  complexity)
- A `--format json` output option
- Caching LLM reviews per file hash
- SARIF output for GitHub code scanning

## License

MIT — see [LICENSE](LICENSE).
