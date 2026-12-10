package main

import (
	"strings"
	"testing"
)

// The local refusals of the new `aq run` fire before any login or network,
// so they are directly testable.
func TestRunCmdRefusesWithoutACommand(t *testing.T) {
	err := runCmd([]string{})
	if err == nil || !strings.Contains(err.Error(), "a command is required") {
		t.Errorf("a bare `aq run` must refuse naming the fix, got: %v", err)
	}
}

func TestRunCmdRefusesAPositionalTarget(t *testing.T) {
	err := runCmd([]string{"mybox", "--", "python", "train.py"})
	if err == nil || !strings.Contains(err.Error(), "aq exec") {
		t.Errorf("the old push-and-ssh shape must refuse and point at `aq exec`, got: %v", err)
	}
}

func TestRunCmdRefusesRefWithoutGit(t *testing.T) {
	err := runCmd([]string{"--ref", "main", "--", "python", "train.py"})
	if err == nil || !strings.Contains(err.Error(), "--ref only applies to --git") {
		t.Errorf("--ref without --git must refuse by name, got: %v", err)
	}
}

func TestResolveNotebookPathIsSourceRelative(t *testing.T) {
	// Contract A, pinned: the wire path is relative to the source root
	// (/workspace/src on the box); the backend resolves it there.
	got, err := resolveNotebookPath("notebooks/train.ipynb", "")
	if err != nil || got != "notebooks/train.ipynb" {
		t.Errorf("a relative notebook path passes through source-relative, got (%q, %v)", got, err)
	}
	if _, err := resolveNotebookPath("/workspace/src/other.ipynb", ""); err == nil {
		t.Error("an absolute path must be refused by name, even one inside the source root")
	}
	if _, err := resolveNotebookPath("/etc/passwd", ""); err == nil {
		t.Error("an absolute path must be refused")
	}
	if _, err := resolveNotebookPath("../outside.ipynb", ""); err == nil {
		t.Error("a path escaping the source folder must be refused")
	}
	uploadDir := "/Users/me/proj"
	got, err = resolveNotebookPath("/Users/me/proj/train.ipynb", uploadDir)
	if err != nil || got != "train.ipynb" {
		t.Errorf("a notebook named from outside the upload folder maps into it, got (%q, %v)", got, err)
	}
	got, err = resolveNotebookPath("proj/nb.ipynb", uploadDir)
	if err != nil || got != "nb.ipynb" {
		t.Errorf("a relative path naming the upload folder strips it, got (%q, %v)", got, err)
	}
}

func TestGitDerivedNameStripsGitSuffix(t *testing.T) {
	if got := gitDerivedName("https://github.com/me/my-proj.git"); got != "my-proj" {
		t.Errorf("gitDerivedName strips .git, got %q", got)
	}
	if got := gitDerivedName("https://github.com/me/my-proj/"); got != "my-proj" {
		t.Errorf("gitDerivedName ignores trailing slashes, got %q", got)
	}
}
