// Package scan collects the files of a repository and runs the
// deterministic (no-LLM) checks on them: pattern scans, Go AST analysis
// and the read-only Go toolchain commands (go vet, go test).
//
// Argus is read-only by design: it never writes to the reviewed
// repository. The only commands it runs are `go vet` and `go test`,
// which do not modify source files.
package scan

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// DefaultMaxFileSize is the largest file Argus will read: 256 KiB.
// Larger files are counted as skipped, not read.
const DefaultMaxFileSize = 256 * 1024

// CodeExtensions are the file extensions Argus treats as source code.
// Go is first-class; the rest get the generic (line-based) checks.
var CodeExtensions = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true,
	".py": true, ".php": true, ".rb": true, ".rs": true, ".java": true,
	".c": true, ".h": true, ".cpp": true, ".hpp": true, ".cs": true,
	".sh": true, ".lua": true, ".kt": true, ".swift": true,
}

// skipDirs are directories never walked into.
var skipDirs = map[string]bool{
	".git": true, "vendor": true, "node_modules": true,
	".idea": true, ".vscode": true, "dist": true, "build": true,
}

// File is one source file collected from the repository.
type File struct {
	// Path is the absolute path on disk.
	Path string
	// Rel is the path relative to the repository root (used in reports).
	Rel string
	// Size in bytes.
	Size int64
}

// IsGo returns true for Go source files.
func (f File) IsGo() bool {
	return strings.HasSuffix(f.Path, ".go")
}

// IsTest returns true for Go test files.
func (f File) IsTest() bool {
	return strings.HasSuffix(f.Path, "_test.go")
}

// Collect walks root and returns the source files worth reviewing,
// plus the number of files skipped (too large, binary, or in a
// skipped directory). The root itself must exist and be a directory.
func Collect(root string) (files []File, skipped int, err error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, 0, err
	}
	if !info.IsDir() {
		return nil, 0, &os.PathError{Op: "collect", Path: root, Err: errNotDir}
	}

	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if path != root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if !CodeExtensions[ext] {
			return nil
		}
		// Never follow a symlink out of the reviewed tree: the
		// target's content would be scanned and sent to the LLM
		// provider as if it were part of the repository. Only
		// regular files are collected, which also keeps the size
		// check honest — lstat on a link measures the link, not
		// the (possibly huge) target.
		if d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() {
			skipped++
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			skipped++
			return nil
		}
		if fi.Size() > DefaultMaxFileSize {
			skipped++
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			rel = path
		}
		files = append(files, File{Path: path, Rel: filepath.ToSlash(rel), Size: fi.Size()})
		return nil
	})
	return files, skipped, err
}

var errNotDir = errNotDirectory{}

type errNotDirectory struct{}

func (errNotDirectory) Error() string { return "not a directory" }

// IsGoProject reports whether root looks like a Go module (has go.mod).
func IsGoProject(root string) bool {
	_, err := os.Stat(filepath.Join(root, "go.mod"))
	return err == nil
}

// HasREADME reports whether root has a README file.
func HasREADME(root string) bool {
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for _, e := range entries {
		name := strings.ToLower(e.Name())
		if name == "readme.md" || name == "readme" || name == "readme.txt" {
			return true
		}
	}
	return false
}
