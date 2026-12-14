package main

import (
	"context"

	"github.com/DannyahIA/argus/internal/review"
	"github.com/DannyahIA/argus/internal/scan"
	"github.com/DannyahIA/argus/internal/secrets"
)

// checkPhase runs the secret scan and the Go toolchain checks. It
// also returns the redactor every outgoing message must go through.
// go test runs the repository's code, so it is opt-in.
func checkPhase(ctx context.Context, abs string, findings []review.Finding, opts reviewOptions) ([]review.Finding, func(string) string) {
	redact := func(s string) string { return s }
	if !opts.noSecrets {
		found, contents := secrets.ScanTree(abs)
		findings = append(findings, found...)
		redact = secrets.Redactor(contents)
	}
	if scan.IsGoProject(abs) {
		findings = append(findings, scan.RunGoBuild(ctx, abs, redact)...)
		findings = append(findings, scan.RunGoVet(ctx, abs, redact)...)
		if opts.runTests {
			findings = append(findings, scan.RunGoTest(ctx, abs, redact)...)
		}
	}
	return findings, redact
}

func redactFindings(findings []review.Finding, redact func(string) string) {
	for i := range findings {
		findings[i].Message = redact(findings[i].Message)
		findings[i].Suggestion = redact(findings[i].Suggestion)
	}
}
