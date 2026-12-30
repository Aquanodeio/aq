package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// testPrivateKey makes a throwaway OpenSSH key and returns the file's bytes.
func testPrivateKey(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen not installed")
	}
	path := filepath.Join(t.TempDir(), "key")
	if out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-N", "", "-f", path).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v: %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRewrapPEM(t *testing.T) {
	key := testPrivateKey(t)
	for _, c := range []struct{ name, in, want string }{
		{"flattened key", strings.ReplaceAll(key, "\n", ""), key},
		{"multi-line key", key, key},
		{"multi-line key, trimmed", strings.TrimSpace(key), key},
		{"not a key", "rpa_abc123", "rpa_abc123"},
	} {
		if got := rewrapPEM(c.in); got != c.want {
			t.Errorf("%s: rewrapPEM gave %d bytes, want %d", c.name, len(got), len(c.want))
		}
	}
}

// A pasted key is several lines. All of them belong to the one field, and the
// field after it still gets its own line.
func TestPromptFromTerminal_ReadsAWholeKey(t *testing.T) {
	key := testPrivateKey(t)
	for name, pasted := range map[string]string{
		"multi-line": key,
		"one line":   strings.ReplaceAll(key, "\n", "") + "\n",
	} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.WriteString(pasted + "next-value\n"); err != nil {
			t.Fatal(err)
		}
		w.Close()
		oldStdin, oldReader := os.Stdin, stdinReader
		os.Stdin, stdinReader = r, nil
		t.Cleanup(func() { os.Stdin, stdinReader = oldStdin, oldReader; r.Close() })

		got, err := promptFromTerminal("Deploy private key", true)
		if err != nil || rewrapPEM(strings.TrimSpace(got)) != key {
			t.Errorf("%s: key did not survive the prompt: %d bytes, %v", name, len(got), err)
		}
		if next, err := promptFromTerminal("Team", false); err != nil || next != "next-value" {
			t.Errorf("%s: next field = %q, %v", name, next, err)
		}
	}
}
