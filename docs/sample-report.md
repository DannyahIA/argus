# Argus Code Review — .

- **Generated:** 2026-12-13 21:17 UTC
- **Provider:** static-only
- **Files scanned:** 29 (0 skipped)
- **Graph:** 7 local packages (+28 external), 29 files, 366 symbols, 1531 edges
- **Findings:** 0 critical, 3 warning, 4 info

## Warning

- **examples/demo/main.go:18** `[long-function]` Function process is 62 lines long (over 50)
  - Suggestion: Consider splitting it into smaller functions with a single responsibility.
- **internal/scan/scanner.go:59** `[long-function]` Function Collect is 51 lines long (over 50)
  - Suggestion: Consider splitting it into smaller functions with a single responsibility.
- **internal/secrets/secrets.go:265** `[long-function]` Function find is 51 lines long (over 50)
  - Suggestion: Consider splitting it into smaller functions with a single responsibility.

## Info

- **examples/demo/main.go** `[missing-test]` Package has no test files
  - Suggestion: Add a main_test.go covering the main paths.
- **examples/demo/main.go:17** `[todo]` TODO marker left in code
  - Suggestion: Resolve it or track it as an issue so it does not rot.
- **examples/demo/store.go** `[missing-test]` Package has no test files
  - Suggestion: Add a store_test.go covering the main paths.
- **internal/secrets/secrets.go** `[large-file]` File has 633 lines (over 500)
  - Suggestion: Consider splitting it into smaller, focused files.

## Context truncated by budget

Only the beginning of these files fits the LLM context:

- **internal/secrets/secrets.go**
- **internal/scan/scanner.go**

## Context cut by budget

23 relevant file(s) ranked for the LLM context but did not fit the budget and are left out of the LLM context:

- **cmd/argus/main.go** (score 135, token budget exhausted)
- **internal/review/finding.go** (score 130, token budget exhausted)
- **internal/scan/checks.go** (score 112, token budget exhausted)
- **internal/secrets/secrets_test.go** (score 90, file limit reached)
- **internal/scan/scan_test.go** (score 79, file limit reached)
- **internal/secrets/table_test.go** (score 79, file limit reached)
- **internal/graph/graph.go** (score 70, file limit reached)
- **internal/review/report.go** (score 52, file limit reached)
- **internal/scan/gotools.go** (score 46, file limit reached)
- **internal/graph/select.go** (score 45, file limit reached)
- **internal/graph/analysis.go** (score 40, file limit reached)
- **internal/llm/gemini.go** (score 40, file limit reached)
- **internal/llm/llm.go** (score 40, file limit reached)
- **internal/llm/ollama.go** (score 40, file limit reached)
- **internal/graph/render.go** (score 36, file limit reached)
- **internal/graph/decls.go** (score 35, file limit reached)
- **cmd/argus/commands.go** (score 30, file limit reached)
- **internal/graph/refs.go** (score 30, file limit reached)
- **internal/review/review_test.go** (score 30, file limit reached)
- **cmd/argus/pipeline_test.go** (score 10, file limit reached)
- … and 3 more

