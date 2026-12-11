# Argus Code Review — .

- **Generated:** 2026-12-11 09:40 UTC
- **Provider:** static-only
- **Files scanned:** 21 (0 skipped)
- **Graph:** 6 local packages (+25 external), 21 files, 228 symbols, 993 edges
- **Findings:** 0 critical, 1 warning, 3 info

## Warning

- **examples/demo/main.go:18** `[long-function]` Function process is 62 lines long (over 50)
  - Suggestion: Consider splitting it into smaller functions with a single responsibility.

## Info

- **examples/demo/main.go** `[missing-test]` Package has no test files
  - Suggestion: Add a main_test.go covering the main paths.
- **examples/demo/main.go:17** `[todo]` TODO marker left in code
  - Suggestion: Resolve it or track it as an issue so it does not rot.
- **examples/demo/store.go** `[missing-test]` Package has no test files
  - Suggestion: Add a store_test.go covering the main paths.
