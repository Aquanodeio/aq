package main

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Folder packing for `aq run` and `aq job run --upload DIR` (Run spec 3.4,
// wire contract B): pack the current folder into a tarball respecting
// .gitignore and .aqignore, refuse known secret filenames unless explicitly
// waived, cap the size client-side, and hand the tarball to the team Uploads
// multipart flow.

const (
	// runUploadMaxBytes is the client-side mirror of the backend's
	// RUN_UPLOAD_MAX_BYTES (contract B, default 2 GiB). The server enforces
	// its own value at create/complete; this one exists so an oversized
	// folder fails in one second on the laptop rather than after a
	// multi-GB upload.
	runUploadMaxBytes int64 = 2 * 1024 * 1024 * 1024
	// runUploadFilename is the stored filename of every aq folder upload.
	runUploadFilename = "aq-run-src.tar.gz"
	// runUploadContentType matches the gzipped tar the packer emits.
	runUploadContentType = "application/gzip"
	// notebookSrcRoot is where the backend unpacks a git/upload source on the
	// box (contract A), and the root a --notebook path resolves against.
	notebookSrcRoot = "/workspace/src"
)

// ignoreRule is one parsed line of a .gitignore or .aqignore file.
type ignoreRule struct {
	segments []string // pattern split on "/"
	negated  bool     // leading "!"
	dirOnly  bool     // trailing "/"
	anchored bool     // pattern carried a "/" (mid or leading): matched against the path from its declaring directory, never against a bare basename
	base     string   // the declaring directory, relative to the pack root ("" = root)
}

// parseIgnoreLine parses one ignore-file line into a rule, or returns nil for
// a line that declares nothing (blank, comment).
//
// Gitignore-lite, documented limitations and all: comments, "!" negation,
// trailing "/" (directory only), and both pattern styles (a pattern with any
// "/" in it is anchored and matched against the path from its declaring
// directory; otherwise it matches a basename at any depth). "*" and "?" work
// within a segment (filepath.Match), "**" only as a whole segment. Backslash
// escaping and character-class bracket expressions are unsupported: a pattern
// using them is treated as a literal segment name, so it can only ever
// under-exclude, and the packer's other layers (default excludes, the
// credential refusal) stay in force regardless.
func parseIgnoreLine(line string) *ignoreRule {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return nil
	}
	var negated bool
	if strings.HasPrefix(line, "!") {
		negated = true
		line = strings.TrimPrefix(line, "!")
	}
	dirOnly := false
	if strings.HasSuffix(line, "/") {
		dirOnly = true
		line = strings.TrimSuffix(line, "/")
	}
	anchored := strings.Contains(line, "/")
	if strings.HasPrefix(line, "/") {
		line = strings.TrimPrefix(line, "/")
	}
	return &ignoreRule{
		segments: splitPatternSegments(line),
		negated:  negated,
		dirOnly:  dirOnly,
		anchored: anchored,
	}
}

// splitPatternSegments splits a pattern on "/", treating a "**" segment as
// its own segment so matchRuleSegments can give it zero-or-more-dirs power.
func splitPatternSegments(line string) []string {
	parts := strings.Split(line, "/")
	// A trailing "/**" is folded away: "build/**" and "build" exclude the
	// same tree once directories prune their subtrees anyway.
	if n := len(parts); n >= 2 && parts[n-1] == "**" {
		parts = parts[:n-1]
	}
	return parts
}

// matchRuleSegments reports whether the rule's pattern matches a path's
// segments, starting at position i of the path. "**" matches zero or more
// segments; every other segment must filepath.Match its pattern.
func matchRuleSegments(pattern []string, path []string) bool {
	if len(pattern) == 0 {
		return false
	}
	switch pattern[0] {
	case "**":
		if len(pattern) == 1 {
			return true
		}
		for i := 0; i <= len(path); i++ {
			if matchRuleSegments(pattern[1:], path[i:]) {
				return true
			}
		}
		return false
	default:
		if len(path) == 0 {
			return false
		}
		ok, _ := filepath.Match(pattern[0], path[0])
		if !ok {
			return false
		}
		if len(pattern) == 1 {
			return len(path) == 1
		}
		return matchRuleSegments(pattern[1:], path[1:])
	}
}

// matches reports whether this rule excludes the given path (relative to the
// pack root, "/"-separated). An unanchored rule matches a basename at any
// depth; an anchored one matches the whole path from its base directory.
func (r *ignoreRule) matches(rel string, isDir bool) bool {
	if r.dirOnly && !isDir {
		return false
	}
	path := strings.Split(rel, "/")
	// Trim the declaring directory off the front so the pattern aligns with
	// the path under base; the base's segments must match exactly.
	base := strings.Split(r.base, "/")
	if r.base != "" && len(path) >= len(base) {
		path = path[len(base):]
	}
	if r.anchored {
		return matchRuleSegments(r.segments, path)
	}
	// Unanchored: the pattern (single segment) matches any one segment of the
	// path.
	for i := 0; i < len(path); i++ {
		ok, _ := filepath.Match(r.segments[0], path[i])
		if ok {
			return true
		}
	}
	if len(r.segments) > 1 {
		return matchRuleSegments(r.segments, path)
	}
	return false
}

// packExcludes are the packer's own always-on exclusions, layered on top of
// whatever .gitignore / .aqignore declare: build noise (the same list a push
// skips) and the folder an earlier `aq run` wrote its outputs into, so an
// aq-out sitting in the packed folder never rides back up on the next run.
func packExcludes() []string {
	return append(defaultExcludes(), "aq-out")
}

// packResult is what one pack produced.
type packResult struct {
	// Tarball is the gzipped tar's path (a temp file the caller removes).
	Tarball string
	// SizeBytes is the tarball's size on disk, the number POST /uploads gets.
	SizeBytes int64
	// Files are the relative paths that went into the tarball, sorted.
	Files []string
	// SkippedNonRegular counts symlinks/devices/etc. left out: the packer
	// archives regular files only, and a skip must be visible, not silent.
	SkippedNonRegular int
}

// packFolder walks from and produces the upload tarball. Waive the
// credential-shaped-path refusal with includeSecretFiles. The returned error
// is a named refusal (secret filenames, size cap) whenever one fires.
func packFolder(from string, includeSecretFiles bool) (*packResult, error) {
	abs, err := resolveLocalDir(from)
	if err != nil {
		return nil, err
	}
	f, err := collectPackFiles(abs, includeSecretFiles)
	if err != nil {
		return nil, err
	}
	tarball, size, err := writePackTarball(abs, f.files)
	if err != nil {
		return nil, err
	}
	return &packResult{
		Tarball:           tarball,
		SizeBytes:         size,
		Files:             f.files,
		SkippedNonRegular: f.skippedNonRegular,
	}, nil
}

// collectedPack is the file set a walk agreed on.
type collectedPack struct {
	files             []string
	skippedNonRegular int
}

// collectPackFiles walks abs once, builds the ignore-rule stack (defaults,
// then each directory's .gitignore, then the root .aqignore's rules), applies
// last-match-wins, and refuses known secret filenames unless waived.
func collectPackFiles(abs string, includeSecretFiles bool) (*collectedPack, error) {
	f := &packFilter{}
	for _, pat := range packExcludes() {
		f.addRule(parseIgnoreLine(pat), "")
	}
	// The root .aqignore comes right after the defaults, before any nested
	// .gitignore rules, so declaration order matches a push's exclude
	// assembly (defaults, then the project's ignore file, then deeper
	// .gitignores as the walk reaches them).
	aqignoreLines, err := readIgnoreFile(filepath.Join(abs, ignoreFileName))
	if err != nil {
		return nil, err
	}
	for _, line := range aqignoreLines {
		f.addRule(parseIgnoreLine(line), "")
	}
	// The ROOT .gitignore loads here too (before the walk): the walk callback
	// below only reads .gitignore files when it ENTERS a subdirectory, and
	// the root itself is entered once with rel "." which returns early.
	rootGitignore, err := readIgnoreFile(filepath.Join(abs, ".gitignore"))
	if err != nil {
		return nil, err
	}
	for _, line := range rootGitignore {
		f.addRule(parseIgnoreLine(line), "")
	}
	out := &collectedPack{}
	err = filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == abs {
				return err
			}
			return nil
		}
		rel, relErr := filepath.Rel(abs, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		// A subdirectory's own .gitignore applies from here down.
		if d.IsDir() && rel != "." {
			gitignore := filepath.Join(path, ".gitignore")
			if _, statErr := os.Stat(gitignore); statErr == nil {
				lines, err := readIgnoreFile(gitignore)
				if err != nil {
					return err
				}
				for _, line := range lines {
					f.addRule(parseIgnoreLine(line), rel)
				}
			}
		}
		if f.excluded(rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			out.skippedNonRegular++
			return nil
		}
		name := d.Name()
		for _, pat := range credentialExcludes() {
			if matchesPattern(pat, name) {
				if includeSecretFiles {
					fmt.Fprintf(os.Stderr, "⚠ including secret-looking file %s (--include-secret-files)\n", rel)
				} else {
					return secretRefusal(rel)
				}
			}
		}
		out.files = append(out.files, rel)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out.files)
	return out, nil
}

// packFilter decides what a pack includes. Rules accumulate in declaration
// order: the defaults, the root .aqignore, then each directory's .gitignore
// as the walk reaches it. Last match wins.
type packFilter struct {
	rules []*ignoreRule
}

// addRule registers one parsed rule; base is the declaring directory,
// relative to the pack root ("" = root). A nil rule (a blank or comment
// line) is a no-op.
func (f *packFilter) addRule(rule *ignoreRule, base string) {
	if rule == nil {
		return
	}
	rule.base = base
	f.rules = append(f.rules, rule)
}

// excluded applies every rule in declaration order, last match wins (so a
// "!" re-include beats an earlier exclude). A directory that matches prunes
// its whole subtree, mirroring git.
func (f *packFilter) excluded(rel string, isDir bool) bool {
	excluded := false
	for _, r := range f.rules {
		if r.matches(rel, isDir) {
			excluded = !r.negated
		}
	}
	return excluded
}

// secretRefusal is the named refusal for a known secret filename found in
// the pack set.
func secretRefusal(rel string) error {
	return fmt.Errorf("refusing to upload %s: it looks like a secret file. "+
		"Move it out of the folder, or pass --include-secret-files to send it anyway", rel)
}

// writePackTarball writes the included files (paths relative to abs) into a
// gzipped tar at a temp file, paths kept relative so extraction lands the
// tree directly inside /workspace/src. Headers use GNU format with no
// ownership metadata: the backend reads header names for its secret scan
// (contract B), and PAX extended headers would add names that are not files.
// Returns the temp path and the tarball's exact size on disk.
func writePackTarball(abs string, files []string) (string, int64, error) {
	tmp, err := os.CreateTemp("", "aq-run-src-*.tar.gz")
	if err != nil {
		return "", 0, fmt.Errorf("could not create the upload tarball: %w", err)
	}
	path := tmp.Name()
	gz := gzip.NewWriter(tmp)
	tw := tar.NewWriter(gz)
	for _, rel := range files {
		full := filepath.Join(abs, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil {
			tw.Close()
			gz.Close()
			tmp.Close()
			return "", 0, fmt.Errorf("could not read %s: %w", rel, err)
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			tw.Close()
			gz.Close()
			tmp.Close()
			return "", 0, fmt.Errorf("could not header %s: %w", rel, err)
		}
		hdr.Name = rel
		hdr.Format = tar.FormatGNU
		if err := tw.WriteHeader(hdr); err != nil {
			tw.Close()
			gz.Close()
			tmp.Close()
			return "", 0, fmt.Errorf("could not write %s into the tarball: %w", rel, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		src, err := os.Open(full)
		if err != nil {
			tw.Close()
			gz.Close()
			tmp.Close()
			return "", 0, fmt.Errorf("could not open %s: %w", rel, err)
		}
		_, err = io.Copy(tw, src)
		src.Close()
		if err != nil {
			tw.Close()
			gz.Close()
			tmp.Close()
			return "", 0, fmt.Errorf("could not pack %s: %w", rel, err)
		}
	}
	if err := tw.Close(); err != nil {
		gz.Close()
		tmp.Close()
		return "", 0, fmt.Errorf("could not finish the tarball: %w", err)
	}
	if err := gz.Close(); err != nil {
		tmp.Close()
		return "", 0, fmt.Errorf("could not finish the tarball: %w", err)
	}
	size, err := tmp.Seek(0, io.SeekEnd)
	if err != nil {
		tmp.Close()
		return "", 0, fmt.Errorf("could not size the tarball: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", 0, err
	}
	if size > runUploadMaxBytes {
		os.Remove(path)
		return "", 0, fmt.Errorf("the packed folder is %s, over the %s upload limit (RUN_UPLOAD_MAX_BYTES). Trim what .gitignore/.aqignore leave out, or push fewer files",
			formatBytes(size), formatBytes(runUploadMaxBytes))
	}
	return path, size, nil
}
