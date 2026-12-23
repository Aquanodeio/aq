package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Aquanodeio/aq/internal/config"
)

func TestMoveWarnsBeforeStoppingForAnUncertainMachine(t *testing.T) {
	cases := []struct {
		name     string
		row      string
		opts     moveOptions
		terminal bool
		answer   string
		moved    bool
		warned   bool
		asked    bool
	}{
		{"confirmed stock says nothing", runpodRow, moveOptions{}, true, "", true, false, false},
		{"AWS on-demand, yes", awsOnDemand, moveOptions{provider: "aws"}, true, "y\n", true, true, true},
		{"AWS on-demand, no", awsOnDemand, moveOptions{provider: "aws"}, true, "\n", false, true, true},
		{"Spot, no", awsSpotRow, moveOptions{spot: true}, true, "n\n", false, true, true},
		{"--yes warns and goes on", awsSpotRow, moveOptions{spot: true, yes: true}, true, "", true, true, false},
		{"no terminal warns and goes on", awsOnDemand, moveOptions{provider: "aws"}, false, "", true, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			orig := isInteractiveStdin
			isInteractiveStdin = func() bool { return c.terminal }
			t.Cleanup(func() { isInteractiveStdin = orig })
			t.Setenv("HOME", t.TempDir())
			writeFakePubKey(t, "ssh-ed25519 AAAA x")

			var out bytes.Buffer
			moved, warnedFirst := false, false
			mux := http.NewServeMux()
			stubSSHKeys(mux)
			mux.HandleFunc("/setups", func(w http.ResponseWriter, r *http.Request) {
				writeData(w, []map[string]any{{"id": "pod-1", "name": "trainer"}})
			})
			mux.HandleFunc("/marketplace/cached", func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, feedBody(accountFeed, c.row))
			})
			mux.HandleFunc("/setups/pod-1/move", func(w http.ResponseWriter, r *http.Request) {
				moved, warnedFirst = true, strings.Contains(out.String(), "aq start")
				writeData(w, map[string]any{"id": "pod-1", "name": "trainer"})
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()

			opts := c.opts
			opts.cred = &config.Credential{APIURL: srv.URL, Token: "aq_sk_test", TeamID: "team-1"}
			opts.target, opts.out, opts.in = "trainer", &out, strings.NewReader(c.answer)
			err := runMove(opts)

			if moved != c.moved || (err == nil) != c.moved {
				t.Fatalf("moved=%v err=%v, want moved=%v", moved, err, c.moved)
			}
			if !c.moved && !strings.Contains(err.Error(), "was not stopped") {
				t.Errorf("a declined move must say the pod still runs: %v", err)
			}
			got := out.String()
			if warned := strings.Contains(got, "stays stopped with its data safe"); warned != c.warned {
				t.Errorf("warned=%v, want %v: %q", warned, c.warned, got)
			}
			if c.warned && c.moved && !warnedFirst {
				t.Error("the warning must print before the pod is stopped")
			}
			if asked := strings.Contains(got, "[y/N]"); asked != c.asked {
				t.Errorf("asked=%v, want %v", asked, c.asked)
			}
		})
	}
}

func TestDeploySendsSpotOnlyWhenAsked(t *testing.T) {
	for _, spot := range []bool{false, true} {
		t.Setenv("HOME", t.TempDir())
		writeFakePubKey(t, "ssh-ed25519 AAAA x")
		var body map[string]any
		inner := (&retryServer{script: []func(http.ResponseWriter){rented}}).handler()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/deployments/deploy-snapshot" {
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				rented(w)
				return
			}
			inner.ServeHTTP(w, r)
		}))
		err := runDeploy(deployOptions{
			cred:     &config.Credential{APIURL: srv.URL, Token: "aq_sk_test", TeamID: "team-1"},
			snapshot: "ext-1", spot: spot, out: &bytes.Buffer{}, errOut: &bytes.Buffer{},
			pollInterval: time.Millisecond, timeout: 5 * time.Second,
		})
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		v, present := body["spot"]
		if present != spot || (spot && v != true) {
			t.Errorf("spot=%v: body carries spot=%v (present %v)", spot, v, present)
		}
	}
}
