package main

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// knownHostsName is the known_hosts file aq owns, wired into every generated
// stanza via UserKnownHostsFile.
//
// A dedicated file, rather than the user's ~/.ssh/known_hosts, is doing real
// work here: GPU providers recycle public IPs aggressively, so an address aq
// recorded will eventually be handed to an unrelated host the user actually
// cares about. Writing into their real known_hosts would then greet them with
// the full-screen REMOTE HOST IDENTIFICATION HAS CHANGED banner against their
// own infrastructure. Isolation keeps that blast radius inside aq's fleet.
const knownHostsName = "aquanode_known_hosts"

func knownHostsPath() (string, error) {
	dir, err := sshDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, knownHostsName), nil
}

// hostKeyName is what a box's host key is kept under (HostKeyAlias): the
// deployment, never the address. Providers hand a released address to the next
// box, and a key kept by address then refuses that new box with ssh's
// "someone could be eavesdropping" banner, wherever it was started from. Kept by
// deployment, a new box has no key yet, and a changed key on the SAME box still
// fails loudly.
func hostKeyName(deploymentID int) string {
	return "aquanode-" + strconv.Itoa(deploymentID)
}

// removeHost drops every entry kept under name from aq's known_hosts.
func removeHost(name string) error {
	path, err := knownHostsPath()
	if err != nil {
		return err
	}
	kept, err := readKnownHostsExcept(path, name)
	if err != nil {
		return err
	}
	if len(kept) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %s: %w", path, err)
		}
		return nil
	}
	return atomicWrite(path, []byte(strings.Join(kept, "\n")+"\n"), 0o600)
}

// readKnownHostsExcept returns aq's known_hosts lines minus those kept under the
// given name. A missing file yields no lines rather than an error.
func readKnownHostsExcept(path, want string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var kept []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if fields := strings.Fields(line); len(fields) > 0 && namesHost(fields[0], want) {
			continue
		}
		kept = append(kept, line)
	}
	return kept, nil
}

// namesHost reports whether a known_hosts host field is keyed by want. ssh
// writes it hashed (`|1|salt|mac`) wherever HashKnownHosts is on, which Debian
// and Ubuntu ship by default, and as a comma list under CheckHostIP.
func namesHost(field, want string) bool {
	if rest, hashed := strings.CutPrefix(field, "|1|"); hashed {
		salt64, mac64, ok := strings.Cut(rest, "|")
		if !ok {
			return false
		}
		salt, saltErr := base64.StdEncoding.DecodeString(salt64)
		mac, macErr := base64.StdEncoding.DecodeString(mac64)
		if saltErr != nil || macErr != nil {
			return false
		}
		sum := hmac.New(sha1.New, salt)
		sum.Write([]byte(want))
		return hmac.Equal(sum.Sum(nil), mac)
	}
	for _, name := range strings.Split(field, ",") {
		if name == want {
			return true
		}
	}
	return false
}
