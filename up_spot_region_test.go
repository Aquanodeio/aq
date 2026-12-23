package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Aquanodeio/aq/internal/api"
	"github.com/Aquanodeio/aq/internal/config"
)

// upBodies runs `aq up` against a server that refuses `refusals` times with
// "no offer matches" and then rents, and returns every raw body it was sent.
func upBodies(t *testing.T, refusals int, opts upOptions) []map[string]any {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	writeFakePubKey(t, "ssh-ed25519 AAAA x")

	var bodies []map[string]any
	inner := (&retryServer{script: []func(http.ResponseWriter){rented}}).handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/deployments/up" {
			inner.ServeHTTP(w, r)
			return
		}
		raw, err := readAll(r)
		if err != nil {
			t.Error(err)
		}
		var b map[string]any
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Errorf("body is not JSON: %s", raw)
		}
		bodies = append(bodies, b)
		if len(bodies) <= refusals {
			refuse409(w)
			return
		}
		rented(w)
	}))
	defer srv.Close()

	opts.cred = &config.Credential{APIURL: srv.URL, Token: "aq_sk_test", TeamID: "team-1"}
	opts.out, opts.errOut = &bytes.Buffer{}, &bytes.Buffer{}
	opts.pollInterval, opts.timeout = 2*time.Millisecond, 5*time.Second
	if err := runUp(opts); err != nil {
		t.Fatalf("runUp: %v", err)
	}
	return bodies
}

// The server reads an absent key and a present empty one differently, so the
// assertion is on the bytes sent, not on the options struct.
func TestUpOmitsSpotAndRegionWhenUnset(t *testing.T) {
	bodies := upBodies(t, 0, upOptions{gpuModel: "L4"})
	if len(bodies) != 1 {
		t.Fatalf("want 1 request, got %d", len(bodies))
	}
	for _, k := range []string{"spot", "region"} {
		if v, ok := bodies[0][k]; ok {
			t.Errorf("unset %s must be absent from the body, got %v", k, v)
		}
	}
}

func TestUpSendsSpotAndRegionOnEveryRetry(t *testing.T) {
	bodies := upBodies(t, 2, upOptions{
		gpuModel: "L4", spot: true, region: "eu-west-1",
		retryUntilUp: true, spotEvery: time.Millisecond, retryGap: time.Millisecond,
	})
	if len(bodies) != 3 {
		t.Fatalf("want 3 requests, got %d", len(bodies))
	}
	for i, b := range bodies {
		if b["spot"] != true || b["region"] != "eu-west-1" {
			t.Errorf("attempt %d body = %v, want spot true and region eu-west-1", i+1, b)
		}
		if _, ok := b["provider"]; ok {
			t.Errorf("attempt %d: --spot and --region must work with no provider in the body: %v", i+1, b)
		}
	}
}

func TestPlacementFlagsRefuseWhatWouldBeDropped(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		when       bool
		positional []string
		want       []string // substrings of the refusal; nil means accepted
	}{
		{"neither flag", nil, true, []string{"host:rig"}, nil},
		{"both", []string{"--spot", "--region=eu-west-1"}, false, nil, nil},
		{"spot queued", []string{"--spot"}, true, nil, []string{"--when-available", "--spot"}},
		{"region queued", []string{"--region=eu-west-1"}, true, nil, []string{"--when-available", "--region"}},
		{"host target", []string{"--spot"}, false, []string{"host:rig"}, []string{"--spot", "host:rig"}},
		{"empty region", []string{"--region="}, false, nil, []string{"--region needs a region code"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fs := flag.NewFlagSet("up", flag.ContinueOnError)
			spot := fs.Bool("spot", false, "")
			region := fs.String("region", "", "")
			if err := fs.Parse(c.args); err != nil {
				t.Fatal(err)
			}
			err := validatePlacementFlags(fs, *spot, false, *region, c.when, c.positional)
			if c.want == nil {
				if err != nil {
					t.Fatalf("unexpected refusal: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected a refusal")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("refusal %q does not name %q", err, w)
				}
			}
		})
	}
}

// The refusal must come from `aq up` itself, not only from the helper.
func TestUpRefusesSpotWithWhenAvailable(t *testing.T) {
	err := up([]string{"--when-available", "--gpu", "L4", "--max-price", "1", "--spot"})
	if err == nil || !strings.Contains(err.Error(), "cannot be combined with --spot") {
		t.Fatalf("want a refusal naming --spot, got %v", err)
	}
}

func TestGPUsMarksOnlySpotRowsAndShowsTheRegionCode(t *testing.T) {
	offers := []api.MarketplaceOffer{
		{GPUShortName: "L4", GPUCount: 1, Provider: "aws", Type: "spot", Region: "Ireland", LocationID: "eu-west-1", Price: 0.3},
		{GPUShortName: "L4", GPUCount: 1, Provider: "aws", Type: "instant", Region: "Ireland", LocationID: "eu-west-1", Price: 0.8},
		{GPUShortName: "A100", GPUCount: 1, Provider: "akash", Type: "instant", Region: "SFO, US", LocationID: "akash1wallet", Price: 1},
	}
	var out bytes.Buffer
	printOffers(&out, offers)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	for i, want := range []string{"TYPE CODE", "spot eu-west-1", "- eu-west-1", "- -"} {
		if got := strings.Join(strings.Fields(lines[i]), " "); !strings.HasSuffix(got, want) {
			t.Errorf("line %d = %q, want it to end %q", i, got, want)
		}
	}

	if got := filterOffers(offers, gpusOptions{region: "EU-WEST-1"}); len(got) != 2 {
		t.Errorf("--region must match the provider's code: got %d rows, want 2", len(got))
	}
}

// A collapsed row whose price is a Spot price must say so: it is the number a
// reader compares against everyone else's on-demand price.
func TestSummaryMarksASpotHeadline(t *testing.T) {
	high := "HIGH"
	offers := []api.MarketplaceOffer{
		{GPUShortName: "L4", GPUCount: 1, Provider: "aws", Type: "instant", Price: 0.2},
		{GPUShortName: "L4", GPUCount: 1, Provider: "aws", Type: "spot", Price: 0.3, AvailabilityLevel: &high},
	}
	rows := summarizeByModel(offers)
	if len(rows) != 1 || !rows[0].spot || rows[0].cheapest != 0.3 {
		t.Fatalf("rows = %+v, want one row headlined by the confirmed Spot offer", rows)
	}
	if !anySpotHeadline(offers) {
		t.Error("the Spot note must print when a headline is Spot")
	}
}
