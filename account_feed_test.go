package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Aquanodeio/aq/internal/api"
	"github.com/Aquanodeio/aq/internal/config"
)

const (
	runpodRow   = `{"gpuShortName":"L4","gpuCount":1,"provider":"runpod","type":"instant","location_id":"EU-RO-1","available":1,"price":0.9}`
	awsSpotRow  = `{"gpuShortName":"L4","gpuCount":1,"provider":"aws","type":"spot","location_id":"eu-west-1","availabilityLevel":"HIGH","price":0.3}`
	awsBrowse   = `{"gpuShortName":"L4","gpuCount":1,"provider":"aws","type":"instant","location_id":"us-east-1","available":4,"price":0.1,"browseOnly":true}`
	readingFeed = `"accountFeeds":{"aws":{"state":"unavailable","reason":"reading","message":"Still reading your AWS account."}}`
	refusedFeed = `"accountFeeds":{"aws":{"state":"unavailable","reason":"account_refused","message":"AWS refused the key."}}`
	accountFeed = `"accountFeeds":{"aws":{"state":"account","readAt":1766500000000}}`
	partialFeed = `"accountFeeds":{"aws":{"state":"account","readAt":1766500000000,"notice":"Two regions did not answer."}}`
	noKeyFeed   = `"accountFeeds":{"aws":{"state":"not_connected"}}`
)

func feedBody(side string, rows ...string) string {
	if side != "" {
		side = "," + side
	}
	return `{"success":true,"cachedAt":1,"data":[` + strings.Join(rows, ",") + `]` + side + `}`
}

// gpusAgainst runs a logged-in `aq gpus` against the given bodies in turn (the
// last repeats) and returns stdout, stderr, the error and the request count.
func gpusAgainst(t *testing.T, opts gpusOptions, bodies ...string) (string, string, error, int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/marketplace/cached" {
			t.Errorf("a logged-in aq gpus must read the team feed, got %s", r.URL.Path)
		}
		if r.Header.Get("x-api-key") != "aq_sk_test" || r.Header.Get("x-team-id") != "team-1" {
			t.Errorf("team feed request carries no credentials: %v", r.Header)
		}
		fmt.Fprint(w, bodies[min(calls, len(bodies)-1)])
		calls++
	}))
	defer srv.Close()
	var out, errOut bytes.Buffer
	opts.apiURL, opts.out, opts.errOut = srv.URL, &out, &errOut
	opts.cred = &config.Credential{Token: "aq_sk_test", TeamID: "team-1"}
	opts.readingGap = time.Millisecond
	if opts.readingFor == 0 {
		opts.readingFor = 5 * time.Second
	}
	err := runGPUs(opts)
	return out.String(), errOut.String(), err, calls
}

func TestGPUsAccountFeedNotes(t *testing.T) {
	_, errOut, err, _ := gpusAgainst(t, gpusOptions{}, feedBody(partialFeed, runpodRow, awsSpotRow))
	if err != nil || !strings.Contains(errOut, "Two regions did not answer.") {
		t.Errorf("notice must reach stderr: err=%v stderr=%q", err, errOut)
	}

	// Not asked about AWS: the other rows still list, nothing waits, exit 0.
	out, errOut, err, calls := gpusAgainst(t, gpusOptions{}, feedBody(readingFeed, runpodRow))
	if err != nil || calls != 1 || !strings.Contains(out, "runpod") || !strings.Contains(errOut, "Still reading your AWS account") {
		t.Errorf("err=%v calls=%d out=%q stderr=%q", err, calls, out, errOut)
	}

	out, errOut, err, _ = gpusAgainst(t, gpusOptions{gpu: "L4"}, feedBody(noKeyFeed, awsBrowse, runpodRow))
	if err != nil || !strings.Contains(out, "browse only") || !strings.Contains(errOut, "aq accounts add aws") {
		t.Errorf("browse-only rows must say so: err=%v out=%q stderr=%q", err, out, errOut)
	}

	// An absent accountFeeds says nothing about what is connected.
	_, errOut, err, _ = gpusAgainst(t, gpusOptions{}, feedBody("", runpodRow))
	if err != nil || strings.Contains(errOut, "not connected") {
		t.Errorf("absent accountFeeds read as not connected: err=%v stderr=%q", err, errOut)
	}
}

func TestGPUsJSONStaysABareArrayAndUnreadAccountExits15(t *testing.T) {
	out, errOut, err, _ := gpusAgainst(t, gpusOptions{jsonOut: true}, feedBody(refusedFeed, runpodRow))
	var rows []map[string]any
	if err != nil || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 1 || !strings.Contains(errOut, "AWS refused the key") {
		t.Fatalf("err=%v out=%q stderr=%q", err, out, errOut)
	}
	if _, ok := rows[0]["browseOnly"]; ok {
		t.Error("browseOnly must stay absent on a row the server did not mark")
	}

	out, _, err, calls := gpusAgainst(t, gpusOptions{jsonOut: true, provider: "aws"}, feedBody(refusedFeed, runpodRow))
	if exitCodeOf(err) != exitAccountFeedUnavailable || strings.TrimSpace(out) != "[]" || calls != 1 {
		t.Fatalf("err=%v out=%q calls=%d; want exit 15, an empty array, no waiting", err, out, calls)
	}
}

func TestGPUsWaitsForAFirstReadOnlyWhenAskedAndOnlySoLong(t *testing.T) {
	reading := feedBody(readingFeed, runpodRow)
	out, _, err, calls := gpusAgainst(t, gpusOptions{provider: "aws"}, reading, reading, feedBody(accountFeed, runpodRow, awsSpotRow))
	if err != nil || calls != 3 || !strings.Contains(out, "eu-west-1") {
		t.Fatalf("err=%v calls=%d out=%q", err, calls, out)
	}
	_, _, err, _ = gpusAgainst(t, gpusOptions{provider: "aws", readingFor: 20 * time.Millisecond}, reading)
	if exitCodeOf(err) != exitAccountFeedUnavailable {
		t.Fatalf("a read that never ends must stop with exit 15, got %v", err)
	}
}

func TestGPUsRejectedLoginFallsBackToTheSharedFeed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/marketplace/cached" {
			writeError(w, http.StatusUnauthorized, "bad key")
			return
		}
		fmt.Fprint(w, feedBody("", runpodRow))
	}))
	defer srv.Close()
	var out, errOut bytes.Buffer
	err := runGPUs(gpusOptions{apiURL: srv.URL, cred: &config.Credential{Token: "old"}, out: &out, errOut: &errOut})
	if err != nil || !strings.Contains(out.String(), "L4") || !strings.Contains(errOut.String(), "aq login") {
		t.Fatalf("err=%v out=%q stderr=%q", err, out.String(), errOut.String())
	}
}

func TestBrowseOnlyRowNeverHeadlinesOrRents(t *testing.T) {
	offers := []api.MarketplaceOffer{
		{GPUShortName: "L4", GPUCount: 1, Provider: "aws", Available: 4, Price: 0.1, BrowseOnly: true},
		{GPUShortName: "L4", GPUCount: 1, Provider: "runpod", Price: 0.9},
	}
	if rows := summarizeByModel(offers); rows[0].provider != "runpod" || rows[0].cheapest != 0.9 {
		t.Errorf("headline = %+v, want the row this team can rent", rows[0])
	}
	if got := matchingOffers(offers, offerSelectFilter{}); len(got) != 1 || got[0].Provider != "runpod" {
		t.Errorf("a browse-only row was a rent candidate: %+v", got)
	}
}

func TestAkashIsNeverMarkedSpot(t *testing.T) {
	if spotOffer(api.MarketplaceOffer{Provider: "akash", Type: "spot"}) {
		t.Error("akash's ordinary supply must not read as Spot")
	}
}

// An unread account may hold the match, so the picker must not say "no offer".
func TestOfferPickNamesAnUnreadAccount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, feedBody(refusedFeed, runpodRow))
	}))
	defer srv.Close()
	client := api.NewAuthed(srv.URL, "aq_sk_test", "team-1")
	_, err := buildOfferSelection(client, &bytes.Buffer{}, offerSelectFilter{provider: "aws"})
	if exitCodeOf(err) != exitAccountFeedUnavailable || strings.Contains(err.Error(), "no offer matches") {
		t.Fatalf("got %v, want exit 15", err)
	}
}

func unreadAccount(reason string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, `{"success":false,"error":"Could not read your AWS account.","data":{"code":"account_feed_unavailable","provider":"aws","reason":%q}}`, reason)
	}
}

func upAgainst(t *testing.T, opts upOptions, script ...func(http.ResponseWriter)) (string, error, int32) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	writeFakePubKey(t, "ssh-ed25519 AAAA x")
	s := &retryServer{script: script}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	var errOut bytes.Buffer
	opts.cred = &config.Credential{APIURL: srv.URL, Token: "aq_sk_test", TeamID: "team-1"}
	opts.out, opts.errOut = &bytes.Buffer{}, &errOut
	opts.pollInterval, opts.timeout, opts.retryGap = 2*time.Millisecond, 5*time.Second, time.Millisecond
	err := runUp(opts)
	return errOut.String(), err, s.calls
}

func TestUpUnreadAccountExits15AndIsNotACapacityAnswer(t *testing.T) {
	_, err, calls := upAgainst(t, upOptions{}, unreadAccount("timeout"))
	got := asAccountFeedUnavailable(asConnectorOffline(err))
	if exitCodeOf(got) != exitAccountFeedUnavailable || calls != 1 {
		t.Fatalf("got %v after %d calls, want exit 15 after one", got, calls)
	}
	for _, want := range []string{"Could not read your AWS account.", "reason: timeout", "nothing about capacity"} {
		if !strings.Contains(got.Error(), want) {
			t.Errorf("message %q lacks %q", got, want)
		}
	}
	if plain := errors.New("x"); asAccountFeedUnavailable(plain) != plain {
		t.Error("other errors must pass through unchanged")
	}
	if !strings.Contains(usageText, "\n  15 ") {
		t.Error("aq --help must document exit 15")
	}
}

func TestRetryUntilUpKeepsAskingThroughAnUnreadAccount(t *testing.T) {
	errOut, err, calls := upAgainst(t, upOptions{retryUntilUp: true},
		unreadAccount("connector_starting"), unreadAccount("connector_starting"), unreadAccount("account_refused"), rented)
	if err != nil || calls != 4 {
		t.Fatalf("err=%v calls=%d, want a box on the 4th ask", err, calls)
	}
	if strings.Count(errOut, "reason=connector_starting") != 1 || strings.Count(errOut, "reason=account_refused") != 1 {
		t.Errorf("each reason must be named once, when it first appears: %q", errOut)
	}

	_, err, _ = upAgainst(t, upOptions{retryUntilUp: true, retryFor: time.Millisecond}, unreadAccount("timeout"))
	if got := asAccountFeedUnavailable(err); exitCodeOf(got) != exitAccountFeedUnavailable || strings.Contains(got.Error(), noOfferMatches) {
		t.Fatalf("a bounded run that never could look must exit 15 and not claim no offer matched, got %v", got)
	}
}
