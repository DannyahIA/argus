// Package secrets is the deterministic, no-LLM scan for hardcoded
// sensitive values: API keys, tokens, private keys, connection
// strings with embedded credentials, JWTs, and high-entropy strings
// assigned to suspiciously named variables.
//
// It exists so a review tool never ships your secrets to a model API
// in order to tell you that you hardcoded them: findings are critical,
// reported by kind and location only (never the value), and Mask
// replaces detected values before any file content reaches an LLM
// provider.
//
// Detection is pattern- and entropy-based, standard library only,
// like everything else in Argus. It is a safety net, not a guarantee:
// novel token formats and split/obfuscated secrets will slip through.
package secrets

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/DannyahIA/argus/internal/review"
)

// Match is one detected secret. Value is the exact text to redact;
// it is never rendered into a finding.
type Match struct {
	Kind  string // e.g. "api-key", "private-key", "connection-string"
	Value string
	Line  int // 1-based
	start int // byte offset of Value in the scanned content
	end   int
}

// Preview is the most of a secret that may ever be shown: a short
// prefix so the owner can recognise which credential it is.
func (m Match) Preview() string {
	if m.Kind == "private-key" || len(m.Value) <= 4 {
		return "***"
	}
	return m.Value[:4] + "***"
}

// pattern is a known credential format. group, when > 0, selects the
// capture group holding the secret value (e.g. only the password of a
// connection string is redacted, not the whole URL).
type pattern struct {
	kind  string
	re    *regexp.Regexp
	group int
}

// knownPatterns are credential formats with recognisable prefixes.
// Length floors keep documentation mentions ("sk-...") from firing.
var knownPatterns = []pattern{
	{"private-key", regexp.MustCompile(`-----BEGIN (?:[A-Z]+ )*PRIVATE KEY(?: BLOCK)?-----`), 0},
	{"api-key", regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}`), 0},
	{"api-key", regexp.MustCompile(`\bsk-(?:proj-)?[A-Za-z0-9_-]{20,}`), 0},
	{"stripe-key", regexp.MustCompile(`\b[sr]k_live_[A-Za-z0-9]{16,}`), 0},
	{"github-token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}`), 0},
	{"github-token", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`), 0},
	{"gitlab-token", regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`), 0},
	{"aws-access-key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), 0},
	{"slack-token", regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`), 0},
	{"google-api-key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`), 0},
	{"sendgrid-key", regexp.MustCompile(`\bSG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43}\b`), 0},
	{"npm-token", regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`), 0},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`), 0},
	// URLs with embedded credentials: scheme, user, password, host.
	// Only the password group is the secret. The password may itself
	// contain "@" (and the user may be empty, as in redis URLs
	// the greedy group stops at the last "@" before the first "/",
	// which is the userinfo/host boundary. A password containing "/"
	// still escapes — that is a declared limit.
	{"connection-string", regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^:/@\s"']*:([^/\s"']+)@`), 1},
}

// assignmentPattern catches quoted literals assigned to a variable
// or key: password = "...", "api_key": "...", etc. Group 1 is the
// name, group 2 the value; the name still has to be suspicious
// (see isSuspiciousName) and the value has to look random.
var assignmentPattern = regexp.MustCompile(
	`([A-Za-z_][A-Za-z0-9_-]*)["']?\s*(?::=|[:=])\s*["'` + "`" + `]([^"'` + "`" + `\s]{8,})["'` + "`" + `]`)

// unquotedPattern catches KEY=value and key: value lines, the usual
// shape in .env, YAML, INI, .properties and shell files. Group 1 is
// the key (dotted keys included), group 2 the value.
var unquotedPattern = regexp.MustCompile(
	`(?im)^[ \t]*(?:-[ \t]+)?(?:(?:export|ENV|ARG)[ \t]+)?(?://\S*:)?([A-Za-z0-9_.-]+)[ \t]*[:=][ \t]*([^\s"'#(){}\[\]]{8,})[ \t\r]*(?:#.*)?$`)

// suspiciousSegments are name segments that mark an assignment as
// credential-shaped. Matching is per segment (camelCase, snake_case
// and dotted names are split first), so "author" and "authority"
// do not fire on the "auth" inside them, while "authToken",
// "db_password" and "API_KEY" still do.
var suspiciousSegments = map[string]bool{
	"password": true, "passwords": true, "passwd": true, "pwd": true,
	"secret": true, "secrets": true, "token": true, "tokens": true,
	"auth": true, "credential": true, "credentials": true,
	"apikey": true, "secretkey": true, "authkey": true,
	"privatekey": true, "accesskey": true,
}

// suspiciousPairs are two-segment spellings of the same ideas:
// api_key, private-key, accessKey.
var suspiciousPairs = map[[2]string]bool{
	{"api", "key"}: true, {"private", "key"}: true, {"access", "key"}: true,
}

// hashSuffixSegments mark a name as holding a digest of a credential
// rather than the credential itself: passwordHash, token_digest.
// A hash is not a usable secret and must not be a critical finding.
var hashSuffixSegments = map[string]bool{
	"hash": true, "digest": true, "fingerprint": true,
}

// suspiciousSuffixes catch names written without a separator:
// PGPASSWORD, clientsecret, authtoken. "auth" and "pwd"-less words
// like "author" are deliberately not here.
var suspiciousSuffixes = []string{
	"password", "passwd", "pwd", "secret", "token", "apikey",
	"secretkey", "authkey", "privatekey", "accesskey",
}

func hasSuspiciousSuffix(segment string) bool {
	for _, suffix := range suspiciousSuffixes {
		if strings.HasSuffix(segment, suffix) {
			return true
		}
	}
	return false
}

// locationSuffixes mark a name as holding an address: TOKEN_URL,
// authDomain.
var locationSuffixes = map[string]bool{
	"url": true, "uri": true, "domain": true, "endpoint": true,
}

// plainLocation is a URL or host name with no userinfo and no query.
var plainLocation = regexp.MustCompile(`^(?:https?://[^@?#\s]+|(?:[a-z0-9-]+\.)+[a-z]{2,})$`)

// portNotPassword matches what the connection-string pattern
// captures from "host:8080?owner=a@b.com".
var portNotPassword = regexp.MustCompile(`^\d{1,5}[?#,]`)

// isAssignedSecret decides whether a name/value pair is a finding.
func isAssignedSecret(name, value string) bool {
	if !isSuspiciousName(name) || !looksRandom(value) || isDummy(value) ||
		hashValuePattern.MatchString(value) {
		return false
	}
	segments := nameSegments(name)
	return !locationSuffixes[segments[len(segments)-1]] || !plainLocation.MatchString(value)
}

// nonCredentialSuffixSegments mark a name as holding metadata about
// a credential rather than the credential itself: tokenName is the
// name of a token, whenTokenLookup is a lookup callback, and
// Auth_Login_FullMethodName is a gRPC method path. Same logic as
// hashSuffixSegments: the value is not usable as a secret.
var nonCredentialSuffixSegments = map[string]bool{
	"name": true, "lookup": true, "header": true,
	"field": true, "label": true, "title": true,
}

// isSuspiciousName reports whether a variable/key name is
// credential-shaped, segment by segment.
func isSuspiciousName(name string) bool {
	segments := nameSegments(name)
	if len(segments) == 0 {
		return false
	}
	if hashSuffixSegments[segments[len(segments)-1]] ||
		nonCredentialSuffixSegments[segments[len(segments)-1]] {
		return false
	}
	// HeaderAccessControlAllowCredentials holds the name of an HTTP
	// header, not a credential: a leading "header" segment wins.
	if segments[0] == "header" {
		return false
	}
	for i, seg := range segments {
		if suspiciousSegments[seg] || hasSuspiciousSuffix(seg) {
			return true
		}
		if i+1 < len(segments) && suspiciousPairs[[2]string{seg, segments[i+1]}] {
			return true
		}
	}
	return false
}

// nameSegments splits an identifier into lowercased word segments:
// "dbPassword" -> [db password], "API_KEY" -> [api key],
// "spring.datasource.password" -> [spring datasource password],
// "author" -> [author].
func nameSegments(name string) []string {
	var segments []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			segments = append(segments, strings.ToLower(string(cur)))
			cur = nil
		}
	}
	runes := []rune(name)
	for i, r := range runes {
		if !isNameRune(r) {
			flush()
			continue
		}
		if len(cur) > 0 {
			prev := cur[len(cur)-1]
			// camelCase boundary, acronym boundary (APIKey -> API,
			// Key), and letter/digit transitions (token2 -> token, 2).
			boundary := isLower(prev) && isUpper(r) ||
				isUpper(prev) && isUpper(r) && i+1 < len(runes) && isLower(runes[i+1]) ||
				isDigit(prev) != isDigit(r)
			if boundary {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return segments
}

func isNameRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}
func isLower(r rune) bool { return r >= 'a' && r <= 'z' }
func isUpper(r rune) bool { return r >= 'A' && r <= 'Z' }
func isDigit(r rune) bool { return r >= '0' && r <= '9' }

// hashValuePattern matches password-hash encodings (bcrypt, argon2).
// Whoever holds one cannot log in with it; it is not a leaked
// credential even when assigned to a suspiciously named variable.
var hashValuePattern = regexp.MustCompile(`^\$(?:2[aby]\$\d{2}\$|argon2(?:i|d|id)\$)`)

// placeholderWords mark a value as a template when one of its
// separator-delimited words is exactly one of them. Substrings do
// not count: "Sup3rTest!9x" is a real password.
var placeholderWords = map[string]bool{
	"example": true, "test": true, "dummy": true, "xxx": true,
	"placeholder": true, "changeme": true, "redacted": true,
	"sample": true, "fake": true, "todo": true, "insert": true,
	"replace": true, "your": true,
}

// placeholderValues are dismissed only as the whole value.
var placeholderValues = map[string]bool{
	"password": true, "password123": true, "secret": true, "change-me": true,
	"null": true, "none": true, "undefined": true, "postgres": true,
	"root": true, "admin": true, "admin123": true, "12345678": true,
	"abcdefgh": true, "letmein": true,
}

var wordSplit = regexp.MustCompile(`[^a-z0-9]+`)

// Find returns every secret match in content, deduplicated and in
// document order. Overlapping matches keep the earliest, most
// specific one (known formats are scanned before assignments).
func Find(content []byte) []Match {
	return find(content, true)
}

// find is Find with the unquoted KEY=value rule optional: in
// programming languages an unquoted right side is an expression,
// so findings only apply it to config-style files.
func find(content []byte, unquoted bool) []Match {
	text := string(content)
	var matches []Match
	add := func(kind, value string, start, end int) {
		if value == "" {
			return
		}
		for _, m := range matches {
			if start < m.end && end > m.start {
				return // overlaps an already-kept, more specific match
			}
		}
		matches = append(matches, Match{
			Kind: kind, Value: value, start: start, end: end,
			Line: 1 + strings.Count(text[:start], "\n"),
		})
	}
	for _, p := range knownPatterns {
		for _, loc := range p.re.FindAllStringSubmatchIndex(text, -1) {
			start, end := loc[2*p.group], loc[2*p.group+1]
			if start < 0 {
				continue
			}
			value := text[start:end]
			if p.kind == "connection-string" && (isDummy(value) || portNotPassword.MatchString(value)) || p.kind != "private-key" && isDocToken(value) {
				continue
			}
			add(p.kind, value, start, end)
		}
	}
	for _, loc := range assignmentPattern.FindAllStringSubmatchIndex(text, -1) {
		name := text[loc[2]:loc[3]]
		start, end := loc[4], loc[5]
		value := text[start:end]
		if isAssignedSecret(name, value) {
			add("hardcoded-secret", value, start, end)
		}
	}
	if unquoted {
		for _, loc := range unquotedPattern.FindAllStringSubmatchIndex(text, -1) {
			name := text[loc[2]:loc[3]]
			start, end := loc[4], loc[5]
			value := text[start:end]
			if isAssignedSecret(name, value) {
				add("hardcoded-secret", value, start, end)
			}
		}
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].start < matches[j].start })
	return matches
}

// isDummy reports whether an assigned value or connection-string
// password is an obvious placeholder.
func isDummy(value string) bool {
	lower := strings.ToLower(value)
	if placeholderValues[lower] || repeated(value) {
		return true
	}
	for _, prefix := range []string{"<", "${", "{{", "$(", "os.getenv", "process.env", "getenv", "your-", "your_"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	for _, word := range wordSplit.Split(lower, -1) {
		if placeholderWords[word] {
			return true
		}
	}
	return false
}

// isDocToken is the much narrower filter for known credential
// formats: only unmistakable documentation values are dismissed.
func isDocToken(value string) bool {
	lower := strings.ToLower(value)
	return strings.Contains(lower, "xxxxxxxx") || strings.HasSuffix(value, "EXAMPLE")
}

func repeated(value string) bool {
	return value != "" && strings.Count(value, value[:1]) == len(value)
}

// looksRandom is the entropy gate for suspicious assignments: long
// enough, high Shannon entropy, and drawn from more than one
// character class. Plain words and paths do not pass.
func looksRandom(value string) bool {
	if len(value) < 12 {
		return false
	}
	if entropy(value) < 3.5 {
		return false
	}
	classes := 0
	for _, class := range []string{
		"abcdefghijklmnopqrstuvwxyz",
		"ABCDEFGHIJKLMNOPQRSTUVWXYZ",
		"0123456789",
		"-_+/=.!@#$%^&*",
	} {
		if strings.ContainsAny(value, class) {
			classes++
		}
	}
	return classes >= 2
}

// entropy is the Shannon entropy of s in bits per character.
func entropy(s string) float64 {
	if s == "" {
		return 0
	}
	counts := map[rune]int{}
	for _, r := range s {
		counts[r]++
	}
	var h float64
	for _, c := range counts {
		p := float64(c) / float64(len(s))
		h -= p * math.Log2(p)
	}
	return h
}

var keyEnd = regexp.MustCompile(`-----END (?:[A-Z]+ )*PRIVATE KEY(?: BLOCK)?-----`)

// Redactor returns a function that removes secrets from free text
// such as compiler errors or model output: the exact values found in
// the given file contents (which lose their assignment context once
// quoted elsewhere), then anything Mask recognises on its own.
func Redactor(contents [][]byte) func(string) string {
	var values []string
	for _, c := range contents {
		for _, m := range Find(c) {
			if m.Kind != "private-key" {
				values = append(values, m.Value)
			}
		}
	}
	// Longest first, so a value containing another is fully removed.
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	return func(text string) string {
		for _, v := range values {
			text = strings.ReplaceAll(text, v, "[REDACTED]")
		}
		return Mask(text)
	}
}

// Mask replaces every detected secret value in content with a
// [REDACTED:<kind>] placeholder. This is the only form in which file
// content may be sent to an LLM provider.
func Mask(content string) string {
	matches := Find([]byte(content))
	if len(matches) == 0 {
		return content
	}
	var b strings.Builder
	pos := 0
	for _, m := range matches {
		// A match starting before pos is already swallowed — e.g. a
		// second BEGIN PRIVATE KEY header inside the body of the
		// first key. Skipping it is what keeps Mask from panicking
		// on nested or concatenated key blocks.
		if m.start < pos {
			continue
		}
		b.WriteString(content[pos:m.start])
		fmt.Fprintf(&b, "[REDACTED:%s]", m.Kind)
		pos = m.end
		// For a private key, also swallow the base64 body and the
		// END line: redacting only the header would still ship the key.
		if m.Kind == "private-key" {
			// Without an END marker, drop everything that follows.
			end := keyEnd.FindStringIndex(content[pos:])
			switch {
			case end != nil:
				pos += end[1]
			case pos < len(content) && strings.IndexByte("\"'`", content[pos]) >= 0:
				// The literal closes right after the header: there is
				// no key body to hide.
			default:
				pos = len(content)
			}
		}
	}
	b.WriteString(content[pos:])
	return b.String()
}

// ScanContent turns the matches in one file into findings. The
// message names the kind and a masked preview, never the value.
//
// Severity depends on where the match lives. A secret in production
// source is critical. The same shape in a test fixture is a warning:
// fixtures are usually fake by design, but a real credential pasted
// into one is still compromised, so it stays visible without
// failing a CI gate. In generated code it is info: nobody hand-wrote
// it, and the fix belongs in the generator or its inputs. Masking is
// unaffected — Find and Mask redact every match regardless of file,
// so nothing here can leak to an LLM provider.
func ScanContent(rel string, content []byte) []review.Finding {
	severity, context := review.SeverityCritical, "source"
	switch {
	case isGeneratedFile(rel, content):
		severity, context = review.SeverityInfo, "generated code"
	case isTestFixture(rel):
		severity, context = review.SeverityWarning, "a test fixture"
	}
	var out []review.Finding
	for _, m := range find(content, unquotedAllowed(rel)) {
		out = append(out, review.Finding{
			Severity: severity,
			File:     rel,
			Line:     m.Line,
			Category: "secret",
			Message: fmt.Sprintf("Hardcoded %s in %s (%s) — treat it as compromised",
				m.Kind, context, m.Preview()),
			Suggestion: "Rotate the credential, move it to an environment variable or secret manager, and purge it from git history.",
			Source:     "static",
		})
	}
	return out
}

// generatedMarker is the standard Go generated-code header
// (https://go.dev/s/generatedcode), also used by other generators.
var generatedMarker = regexp.MustCompile(`(?m)^// Code generated .* DO NOT EDIT\.$`)

// isGeneratedFile reports whether a file is machine-generated, by
// the standard header or by well-known generated-file naming.
func isGeneratedFile(rel string, content []byte) bool {
	name := strings.ToLower(filepath.Base(rel))
	for _, suffix := range []string{
		".pb.go", "_generated.go", ".gen.go", "_mock.go", ".mock.go",
		"_string.go", ".generated.ts", ".generated.js",
	} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	if strings.HasPrefix(name, "mock_") {
		return true
	}
	// The header only counts near the top of the file, before the
	// package clause — a mention deep in a hand-written file is
	// documentation, not a generator stamp.
	head := content[:min(len(content), 1024)]
	loc := generatedMarker.FindIndex(head)
	if loc == nil {
		return false
	}
	pkg := bytes.Index(head, []byte("\npackage "))
	if bytes.HasPrefix(head, []byte("package ")) {
		pkg = 0
	}
	if pkg >= 0 && pkg < loc[0] {
		return false
	}
	return true
}

// isTestFixture reports whether a path is test code or test data,
// where credential-shaped values are usually fake by design.
func isTestFixture(rel string) bool {
	slash := filepath.ToSlash(strings.ToLower(rel))
	name := filepath.Base(slash)
	if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, ".insecure") ||
		strings.Contains(name, ".test.") || strings.Contains(name, ".spec.") {
		return true
	}
	for _, dir := range []string{
		"testdata/", "fixtures/", "fixture/", "_fixture/",
		"tests/", "test/", "__tests__/", "e2e/",
	} {
		if strings.HasPrefix(slash, dir) || strings.Contains(slash, "/"+dir) {
			return true
		}
	}
	return false
}

func unquotedAllowed(rel string) bool {
	name := strings.ToLower(filepath.Base(rel))
	ext := filepath.Ext(name)
	if ext == ".sh" || ext == ".txt" || ext == ".tfvars" || name == ".npmrc" ||
		name == ".netrc" || strings.HasPrefix(name, "dockerfile") || strings.HasPrefix(name, ".env") {
		return true
	}
	return configExtensions[ext] && ext != ".json"
}

// configExtensions are non-code files where secrets also live. The
// main review collects code files; ScanTree covers these so a leaked
// .env or YAML config is not a blind spot.
var configExtensions = map[string]bool{
	".yaml": true, ".yml": true, ".json": true, ".toml": true,
	".ini": true, ".cfg": true, ".conf": true, ".properties": true,
	".pem": true, ".key": true, ".env": true,
}

var skipDirs = map[string]bool{
	".git": true, "vendor": true, "node_modules": true,
	".idea": true, ".vscode": true, "dist": true, "build": true,
}

// maxFileSize is generous: a secret does not care how big its file
// is. Anything larger is reported, never skipped silently.
const maxFileSize = 5 * 1024 * 1024

// scanPaths lists every regular file under root that the secret scan
// covers, plus the ones too large to read. No extension filter:
// credentials live in Dockerfiles, .npmrc, key files and notes too.
func scanPaths(root string) (paths, tooLarge []string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		name := strings.ToLower(d.Name())
		// .env.example-style templates hold placeholders by design.
		if strings.HasSuffix(name, ".example") || strings.HasSuffix(name, ".sample") ||
			strings.HasSuffix(name, ".template") {
			return nil
		}
		// Never follow a symlink out of the reviewed tree: a file
		// pointing at ~/.ssh/id_rsa must not be read, scanned or
		// shipped to a provider. Only regular files are read.
		if d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if fi.Size() > maxFileSize {
			tooLarge = append(tooLarge, p)
			return nil
		}
		paths = append(paths, p)
		return nil
	})
	return paths, tooLarge
}

// decodeUTF16 converts BOM-marked UTF-16 to UTF-8. Windows
// PowerShell writes it by default, and its NUL bytes would otherwise
// get the file dismissed as binary.
func decodeUTF16(content []byte) []byte {
	var order binary.ByteOrder
	switch {
	case bytes.HasPrefix(content, []byte{0xFF, 0xFE}):
		order = binary.LittleEndian
	case bytes.HasPrefix(content, []byte{0xFE, 0xFF}):
		order = binary.BigEndian
	default:
		return content
	}
	units := make([]uint16, 0, len(content)/2)
	for i := 2; i+1 < len(content); i += 2 {
		units = append(units, order.Uint16(content[i:]))
	}
	return []byte(string(utf16.Decode(units)))
}

// isBinary uses the usual heuristic: a NUL byte near the start.
func isBinary(content []byte) bool {
	return bytes.IndexByte(content[:min(len(content), 8000)], 0) >= 0
}

// readCapped reads a regular file of at most maxFileSize bytes.
// Symlinks and special files are refused, and the size cap is
// enforced on the bytes actually read — not on lstat metadata,
// which for a symlink describes the link, not its target.
func readCapped(p string) ([]byte, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxFileSize {
		return nil, fmt.Errorf("secrets: refusing to read %s", p)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	content, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(content) > maxFileSize {
		return nil, fmt.Errorf("secrets: %s exceeds size cap", p)
	}
	return content, nil
}

// ScanTree scans every text file under root. It also returns the
// contents of the files with matches, for building a Redactor.
func ScanTree(root string) ([]review.Finding, [][]byte) {
	var out []review.Finding
	var matched [][]byte
	paths, tooLarge := scanPaths(root)
	for _, p := range paths {
		content, err := readCapped(p)
		if err != nil {
			continue
		}
		if content = decodeUTF16(content); isBinary(content) {
			continue
		}
		if found := ScanContent(relative(root, p), content); len(found) > 0 {
			out = append(out, found...)
			matched = append(matched, content)
		}
	}
	for _, p := range tooLarge {
		out = append(out, review.Finding{
			Severity:   review.SeverityWarning,
			File:       relative(root, p),
			Category:   "secret-scan-skipped",
			Message:    fmt.Sprintf("File is over %d MB and was NOT scanned for secrets", maxFileSize>>20),
			Suggestion: "Check it by hand, or keep large artifacts out of the repository.",
			Source:     "static",
		})
	}
	return out, matched
}

func relative(root, p string) string {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		rel = p
	}
	return filepath.ToSlash(rel)
}
