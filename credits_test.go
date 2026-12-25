package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Aquanodeio/aq/internal/api"
)

type creditsServer struct {
	line      string
	balances  []float64 // one per read, the last repeats
	reads     int
	checkouts []map[string]string
}

func (s *creditsServer) client(t *testing.T) *api.Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /credits", func(w http.ResponseWriter, _ *http.Request) {
		i := min(s.reads, len(s.balances)-1)
		s.reads++
		writeData(w, map[string]any{"credits": s.balances[i], "line": s.line})
	})
	mux.HandleFunc("GET /comfy/pricing", func(w http.ResponseWriter, _ *http.Request) {
		writeData(w, map[string]any{"packs": []map[string]any{
			{"id": "10", "priceUsd": 10, "credits": 1000}, {"id": "25", "priceUsd": 25, "credits": 2500},
		}})
	})
	mux.HandleFunc("POST /credits/packs/checkout", func(w http.ResponseWriter, r *http.Request) {
		body := map[string]string{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.checkouts = append(s.checkouts, body)
		writeData(w, map[string]any{"url": "https://pay.test/abc"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return api.NewAuthed(srv.URL, "aq_sk_x", "team-1")
}

func buyOptions(pack string, wait bool) creditsBuyOptions {
	clock := time.Unix(0, 0)
	return creditsBuyOptions{
		packID: pack, wait: wait, timeout: time.Minute,
		now:   func() time.Time { return clock },
		sleep: func(d time.Duration) { clock = clock.Add(d) },
	}
}

func TestCreditsBuyPrintsTheLinkAndExits(t *testing.T) {
	s := &creditsServer{line: "comfy", balances: []float64{0}}
	var out bytes.Buffer
	if err := runCreditsBuy(s.client(t), buyOptions("25", false), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "https://pay.test/abc") || !strings.Contains(out.String(), "$25.00") {
		t.Fatalf("out = %q", out.String())
	}
	if len(s.checkouts) != 1 || s.checkouts[0]["packId"] != "25" || s.checkouts[0]["rail"] != "whop" {
		t.Fatalf("checkouts = %v", s.checkouts)
	}
}

func TestCreditsBuyWaitSeesThePaymentWhileAMachineBurnsCredit(t *testing.T) {
	s := &creditsServer{line: "comfy", balances: []float64{900, 700, 400, 1395}}
	var out bytes.Buffer
	if err := runCreditsBuy(s.client(t), buyOptions("10", true), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Payment received. Balance: 1395 credits ($13.95)") {
		t.Fatalf("out = %q", out.String())
	}
}

func TestCreditsBuyWaitTimesOutWithItsOwnExitCode(t *testing.T) {
	s := &creditsServer{line: "comfy", balances: []float64{5}}
	err := runCreditsBuy(s.client(t), buyOptions("10", true), &bytes.Buffer{})
	var exit *exitError
	if !errors.As(err, &exit) || exit.code != exitWatchTimeout {
		t.Fatalf("got %v", err)
	}
}

func TestCreditsBuyRefusesBeforeMakingALink(t *testing.T) {
	for name, tc := range map[string]struct{ line, pack, want string }{
		"run team":     {"general", "10", "aq keys add"},
		"unknown pack": {"comfy", "11", "10 ($10), 25 ($25)"},
		"no pack":      {"comfy", "", "10 ($10), 25 ($25)"},
	} {
		s := &creditsServer{line: tc.line, balances: []float64{0}}
		err := runCreditsBuy(s.client(t), buyOptions(tc.pack, false), &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), tc.want) || len(s.checkouts) != 0 {
			t.Errorf("%s: err %v, checkouts %v", name, err, s.checkouts)
		}
	}
}
