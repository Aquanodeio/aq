package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Aquanodeio/aq/internal/config"
)

const survivingHostLine = "198.51.100.4 ssh-ed25519 KEEP"

// newBoxServer serves the calls `aq up` and `aq deploy` make, reporting one
// ACTIVE box whose sshd is at sshURL.
func newBoxServer(t *testing.T, sshURL string) *config.Credential {
	t.Helper()
	mux := http.NewServeMux()
	stubDeploymentList(mux)
	mux.HandleFunc("/settings/ssh-keys", func(w http.ResponseWriter, r *http.Request) {
		writeData(w, []map[string]any{{"id": "k1", "name": "x", "public_key": "ssh-ed25519 AAAA x"}})
	})
	created := func(w http.ResponseWriter, r *http.Request) {
		writeData(w, map[string]any{"deploymentId": 7, "projectId": "p", "status": "PENDING"})
	}
	mux.HandleFunc("/deployments/up", created)
	mux.HandleFunc("/deployments/deploy-snapshot", created)
	mux.HandleFunc("/deployments/7/status", func(w http.ResponseWriter, r *http.Request) {
		writeData(w, map[string]any{"deploymentId": 7, "status": "ACTIVE", "deployment": map[string]any{
			"id": 7, "status": "ACTIVE",
			"service_urls":        []map[string]any{{"port": 22, "url": sshURL}},
			"service_credentials": map[string]any{"template": "comfyui", "url": "https://comfy.example.test"},
		}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &config.Credential{APIURL: srv.URL, Token: "aq_sk_test", TeamID: "team-1"}
}

// seedKnownHosts gives the test its own HOME holding the given known_hosts lines.
func seedKnownHosts(t *testing.T, lines ...string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeFakePubKey(t, "ssh-ed25519 AAAA x")
	path := filepath.Join(home, ".ssh", knownHostsName)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("seed known_hosts: %v", err)
	}
	return path
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// hashedHostLine is what ssh writes under HashKnownHosts.
func hashedHostLine(pattern string) string {
	salt := []byte("01234567890123456789")
	sum := hmac.New(sha1.New, salt)
	sum.Write([]byte(pattern))
	enc := base64.StdEncoding.EncodeToString
	return "|1|" + enc(salt) + "|" + enc(sum.Sum(nil)) + " ssh-ed25519 STALE"
}

func TestNewBoxPrunesTheStaleHostKeyForItsAddress(t *testing.T) {
	stale := map[string]struct{ url, line string }{
		"port 22":       {"http://203.0.113.9:22", "203.0.113.9 ssh-ed25519 STALE"},
		"non-22 port":   {"http://203.0.113.9:41022", "[203.0.113.9]:41022 ssh-ed25519 STALE"},
		"hashed":        {"http://203.0.113.9:22", hashedHostLine("203.0.113.9")},
		"hashed non-22": {"http://203.0.113.9:41022", hashedHostLine("[203.0.113.9]:41022")},
		"name and addr": {"http://203.0.113.9:22", "box.example.test,203.0.113.9 ssh-ed25519 STALE"},
	}
	type route func(cred *config.Credential, out, errOut *bytes.Buffer, probe func(string) bool) error
	up := func(template string) route {
		return func(cred *config.Credential, out, errOut *bytes.Buffer, probe func(string) bool) error {
			return runUp(upOptions{cred: cred, template: template, out: out, errOut: errOut,
				probe: probe, pollInterval: time.Millisecond, timeout: time.Second})
		}
	}
	deploy := func(template string) route {
		return func(cred *config.Credential, out, errOut *bytes.Buffer, probe func(string) bool) error {
			return runDeploy(deployOptions{cred: cred, snapshot: "s1", template: template, out: out, errOut: errOut,
				probe: probe, pollInterval: time.Millisecond, timeout: time.Second})
		}
	}
	routes := map[string]route{
		"up":             up(""),
		"up comfyui":     up(templateComfyUI),
		"deploy":         deploy(""),
		"deploy comfyui": deploy(templateComfyUI),
	}
	for routeName, run := range routes {
		for name, c := range stale {
			t.Run(routeName+"/"+name, func(t *testing.T) {
				path := seedKnownHosts(t, c.line, survivingHostLine)
				cred := newBoxServer(t, c.url)
				// The key must be gone before the app answers, not only by the end.
				probe := func(string) bool {
					if got := readFile(t, path); strings.Contains(got, "STALE") {
						t.Errorf("stale key still present while waiting on the app:\n%s", got)
					}
					return true
				}
				var out, errOut bytes.Buffer
				if err := run(cred, &out, &errOut, probe); err != nil {
					t.Fatalf("run: %v\n%s", err, errOut.String())
				}
				if got := readFile(t, path); got != survivingHostLine+"\n" {
					t.Errorf("want only the other host's entry, got:\n%s", got)
				}
			})
		}
	}
}

func TestNewBoxKeepsTheSameAddressOnAnotherPort(t *testing.T) {
	other := "[203.0.113.9]:5000 ssh-ed25519 KEEP"
	path := seedKnownHosts(t, "203.0.113.9 ssh-ed25519 KEEP", other, hashedHostLine("[203.0.113.9]:6000"))
	cred := newBoxServer(t, "http://203.0.113.9:41022")
	var out, errOut bytes.Buffer
	if err := runUp(upOptions{cred: cred, out: &out, errOut: &errOut, pollInterval: time.Millisecond, timeout: time.Second}); err != nil {
		t.Fatalf("runUp: %v", err)
	}
	if got := readFile(t, path); strings.Count(got, "\n") != 3 {
		t.Errorf("entries for other ports must survive, got:\n%s", got)
	}
}

func TestNewBoxPruneFailureWarnsAndDoesNotFailUp(t *testing.T) {
	path := seedKnownHosts(t)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// A directory in the file's place cannot be read.
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	cred := newBoxServer(t, "http://203.0.113.9:22")
	var out, errOut bytes.Buffer
	if err := runUp(upOptions{cred: cred, out: &out, errOut: &errOut, pollInterval: time.Millisecond, timeout: time.Second}); err != nil {
		t.Fatalf("runUp must not fail over a prune: %v", err)
	}
	if n := strings.Count(errOut.String(), "could not prune the known_hosts entry for 203.0.113.9"); n != 1 {
		t.Errorf("want one warning, got %d:\n%s", n, errOut.String())
	}
}
