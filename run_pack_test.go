package main

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// packFixture builds a folder with a few files and ignore files, then packs it.
func packFixture(t *testing.T, includeSecretFiles bool) (*packResult, []string) {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, body string) {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("train.py", "print(1)\n")
	write("node_modules/x/index.js", "junk\n")
	write("sub/data.csv", "a,b\n")
	write("sub/secret.log", "x\n")
	write(".gitignore", "sub/secret.log\n")
	write(".aqignore", "*.csv\n")

	res, err := packFolder(dir, includeSecretFiles)
	if err != nil {
		t.Fatalf("packFolder: %v", err)
	}
	t.Cleanup(func() { os.Remove(res.Tarball) })

	f, err := os.Open(res.Tarball)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
	}
	return res, names
}

func TestPackFolderRespectsGitignoreAndAqignore(t *testing.T) {
	res, names := packFixture(t, false)
	for _, name := range names {
		if strings.Contains(name, "node_modules") || strings.Contains(name, "secret.log") || strings.HasSuffix(name, ".csv") {
			t.Errorf("ignored file %s must not be packed, got %v", name, names)
		}
	}
	if !contains(names, "train.py") {
		t.Errorf("train.py must be packed, got %v", names)
	}
	if contains(names, "sub/data.csv") {
		t.Errorf(".aqignore's *.csv must exclude data.csv, got %v", names)
	}
	if res.SizeBytes <= 0 || res.SizeBytes > runUploadMaxBytes {
		t.Errorf("tarball size %d must be the real, positive size", res.SizeBytes)
	}
}

func TestPackFolderRefusesSecretFilenamesByName(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "train.py"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "id_rsa"), []byte("key\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := packFolder(dir, false)
	if err == nil {
		t.Fatal("a secret filename must be refused")
	}
	msg := err.Error()
	if !strings.Contains(msg, "id_rsa") || !strings.Contains(msg, "--include-secret-files") {
		t.Errorf("refusal must name the file and the waiver flag, got: %s", msg)
	}
}

func TestPackFolderIncludeSecretFilesWaivesTheRefusal(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("X=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := packFolder(dir, true)
	if err != nil {
		t.Fatalf("--include-secret-files must waive the refusal: %v", err)
	}
	t.Cleanup(func() { os.Remove(res.Tarball) })
	found := false
	for _, f := range res.Files {
		if f == ".env" {
			found = true
		}
	}
	if !found {
		t.Errorf("--include-secret-files must include .env, got %v", res.Files)
	}
}

func TestIgnoreRuleMatchesAnchoredAndNegatedPatterns(t *testing.T) {
	cases := []struct {
		line   string
		rel    string
		isDir  bool
		result bool
	}{
		{"build/", "build", true, true},
		{"build/", "src/build", true, true},
		{"build/", "build/out.o", false, false}, // dir-only, but the dir prune handles the subtree
		{"/rootonly.txt", "rootonly.txt", false, true},
		{"/rootonly.txt", "sub/rootonly.txt", false, false},
		{"docs/**/*.md", "docs/a/b.md", false, true},
		{"*.log", "deep/nested/x.log", false, true},
	}
	for _, c := range cases {
		rule := parseIgnoreLine(c.line)
		if rule == nil {
			t.Fatalf("line %q must parse", c.line)
		}
		if got := rule.matches(c.rel, c.isDir); got != c.result {
			t.Errorf("parseIgnoreLine(%q).matches(%q, %v) = %v, want %v", c.line, c.rel, c.isDir, got, c.result)
		}
	}
	negated := parseIgnoreLine("!keep.log")
	if !negated.negated {
		t.Error("! lines must parse as negated")
	}
}
