package main

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Aquanodeio/aq/internal/api"
)

// hashedHostLine is what ssh writes under HashKnownHosts.
func hashedHostLine(name string) string {
	salt := []byte("01234567890123456789")
	sum := hmac.New(sha1.New, salt)
	sum.Write([]byte(name))
	enc := base64.StdEncoding.EncodeToString
	return "|1|" + enc(salt) + "|" + enc(sum.Sum(nil)) + " ssh-ed25519 GONE"
}

func TestRemoveHostPrunesOnlyThatDeployment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".ssh", knownHostsName)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	lines := []string{"aquanode-7 ssh-ed25519 GONE", hashedHostLine("aquanode-7"), "aquanode-77 ssh-ed25519 KEEP", hashedHostLine("aquanode-8")}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeHost(hostKeyName(7)); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := lines[2] + "\n" + lines[3] + "\n"; string(got) != want {
		t.Errorf("got:\n%swant:\n%s", got, want)
	}
}

// Real ssh against a real sshd, on ONE address whose machine changes, the way a
// provider reuses it. ssh checks the host key before it logs in, so no account is
// needed: a refused login is as far as this has to get.
func TestReusedAddressIsANewBoxButAChangedBoxIsRefused(t *testing.T) {
	sshd := "/usr/sbin/sshd"
	if _, err := os.Stat(sshd); err != nil {
		t.Skip("no sshd here")
	}
	dir := t.TempDir()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	l.Close()

	boot := func(machine string) (stop func()) {
		key := filepath.Join(dir, machine)
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen: %v %s", err, out)
		}
		cmd := exec.Command(sshd, "-D", "-e", "-f", "/dev/null", "-h", key, "-p", port, "-o", "ListenAddress=127.0.0.1", "-o", "PidFile=none")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 100; i++ {
			if c, err := net.Dial("tcp", "127.0.0.1:"+port); err == nil {
				c.Close()
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		return func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
	}
	connect := func(id int) string {
		dep := api.Deployment{ID: id, Name: "box", AppURL: "ssh://127.0.0.1:" + port}
		cfg := filepath.Join(dir, "config")
		stanzas := renderManagedConfig(entriesFor(dep, filepath.Join(dir, "none"), filepath.Join(dir, "known")))
		if err := os.WriteFile(cfg, []byte(stanzas), 0o600); err != nil {
			t.Fatal(err)
		}
		out, _ := exec.Command("ssh", "-F", cfg, "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "aq-"+strconv.Itoa(id), "true").CombinedOutput()
		return string(out)
	}
	refused := func(out string) bool { return strings.Contains(out, "Host key verification failed") }
	reached := func(out string) bool { return strings.Contains(out, "Permission denied") }

	stop := boot("first")
	if out := connect(7); !reached(out) {
		t.Fatalf("first box: %s", out)
	}
	stop()
	defer boot("second")()
	if out := connect(8); refused(out) || !reached(out) {
		t.Errorf("a new deployment on a reused address was refused:\n%s", out)
	}
	if out := connect(7); !refused(out) {
		t.Errorf("the same deployment came back with another host key and was not refused:\n%s", out)
	}
}
