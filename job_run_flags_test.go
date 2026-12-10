package main

import (
	"strings"
	"testing"
)

// Local refusals of the new `aq job run` source flags, all firing before any
// login or network.
func TestJobRunRefusesTwoNewSourcesAtOnce(t *testing.T) {
	err := jobRun([]string{"--git", "https://github.com/me/proj", "--upload", "./x", "--", "python", "train.py"})
	if err == nil || !strings.Contains(err.Error(), "exactly one source") {
		t.Errorf("--git + --upload must refuse naming the XOR, got: %v", err)
	}
}

func TestJobRunRefusesNotebookWithoutAGitOrUploadSource(t *testing.T) {
	err := jobRun([]string{"--image", "repo/img:1", "--notebook", "train.ipynb"})
	if err == nil || !strings.Contains(err.Error(), "--notebook needs a git or upload source") {
		t.Errorf("--notebook on an --image job must refuse by name, got: %v", err)
	}
}

func TestJobRunRefusesNotebookAndCommandTogether(t *testing.T) {
	err := jobRun([]string{"--git", "https://github.com/me/proj", "--notebook", "train.ipynb", "--", "python", "x.py"})
	if err == nil || !strings.Contains(err.Error(), "one entrypoint") {
		t.Errorf("--notebook + command must refuse: one entrypoint, got: %v", err)
	}
}

func TestJobRunRefusesNotebookOnAVersionSource(t *testing.T) {
	err := jobRun([]string{"mypod", "3", "--notebook", "train.ipynb"})
	if err == nil {
		t.Fatal("a version-source job has no notebook holder and must refuse")
	}
}

func TestJobRunRefusesRegistrySecretOffImageSource(t *testing.T) {
	err := jobRun([]string{"--git", "https://github.com/me/proj", "--registry-secret", "s", "--", "python", "x.py"})
	if err == nil || !strings.Contains(err.Error(), "--registry-secret only applies to an --image job") {
		t.Errorf("got: %v", err)
	}
}
