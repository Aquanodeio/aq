package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Aquanodeio/aq/internal/api"
)

// seenRequest is what a verb actually put on the wire.
type seenRequest struct {
	Method, Path, RawQuery, Team string
	Body                         map[string]any
	RawBody                      string
}

// stub serves one canned envelope per "METHOD path" and records every request,
// so each verb is asserted against the endpoint it really hit.
func stub(t *testing.T, answers map[string]string) (*api.Client, *[]seenRequest) {
	t.Helper()
	var seen []seenRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req := seenRequest{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery, Team: r.Header.Get("x-team-id"), RawBody: string(raw)}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &req.Body)
		}
		seen = append(seen, req)
		ans, ok := answers[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"success":false,"error":"no stub"}`))
			return
		}
		_, _ = w.Write([]byte(ans))
	}))
	t.Cleanup(srv.Close)
	return api.NewAuthed(srv.URL, "tok", "team-1"), &seen
}

func TestLimitsListHitsTeamsSpendLimits(t *testing.T) {
	c, seen := stub(t, map[string]string{"GET /teams/spend-limits": `{"success":true,"data":{"limits":[{"id":"l1","subjectType":"apiKey","subjectId":"k1","subjectLabel":"ci","monthlyCapCents":12345,"perRunCapCents":null}]}}`})
	var out bytes.Buffer
	if err := runLimitsList(c, &out); err != nil {
		t.Fatal(err)
	}
	if (*seen)[0].Method != "GET" || (*seen)[0].Path != "/teams/spend-limits" || (*seen)[0].Team != "team-1" {
		t.Fatalf("wrong request: %+v", (*seen)[0])
	}
	if !strings.Contains(out.String(), "$123.45") || !strings.Contains(out.String(), "none") {
		t.Fatalf("table lacks the cap or the absent-cap marker:\n%s", out.String())
	}
}

func TestLimitsSetSendsOnlyTheCapsGivenAndNullToRemove(t *testing.T) {
	c, seen := stub(t, map[string]string{"PUT /teams/spend-limits": `{"success":true,"data":{"id":"l1","subjectType":"apiKey","subjectId":"k1","monthlyCapCents":900,"perRunCapCents":null}}`})
	req, err := buildSetLimit("", "k1", true, "900", true, "none")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runLimitsSet(c, req, &out); err != nil {
		t.Fatal(err)
	}
	r := (*seen)[0]
	if r.Method != "PUT" || r.Path != "/teams/spend-limits" {
		t.Fatalf("wrong endpoint: %+v", r)
	}
	if r.Body["subjectType"] != "apiKey" || r.Body["subjectId"] != "k1" || r.Body["monthlyCapCents"] != float64(900) {
		t.Fatalf("body = %s", r.RawBody)
	}
	if v, present := r.Body["perRunCapCents"]; !present || v != nil {
		t.Fatalf("\"none\" must send an explicit null, body = %s", r.RawBody)
	}

	// A cap not named stays OFF the wire (the server reads absent as unchanged).
	req, _ = buildSetLimit("u1", "", false, "", true, "50")
	_ = runLimitsSet(c, req, &out)
	if _, present := (*seen)[1].Body["monthlyCapCents"]; present {
		t.Fatalf("monthlyCapCents must be absent, body = %s", (*seen)[1].RawBody)
	}
	if (*seen)[1].Body["subjectType"] != "member" {
		t.Fatalf("--member must send subjectType member, body = %s", (*seen)[1].RawBody)
	}
}

func TestLimitsSetRefusesBadInputBeforeAnyCall(t *testing.T) {
	cases := []struct {
		member, key  string
		mp           bool
		m            string
		pp           bool
		p            string
		wantContains string
	}{
		{"", "", true, "5", false, "", "usage"},
		{"u", "k", true, "5", false, "", "not both"},
		{"u", "", false, "", false, "", "monthly-cents, --per-run-cents"},
		{"u", "", true, "0", false, "", "whole number of cents"},
		{"u", "", true, "abc", false, "", "whole number of cents"},
	}
	for _, tc := range cases {
		if _, err := buildSetLimit(tc.member, tc.key, tc.mp, tc.m, tc.pp, tc.p); err == nil || !strings.Contains(err.Error(), tc.wantContains) {
			t.Errorf("buildSetLimit(%+v) err = %v, want it to contain %q", tc, err, tc.wantContains)
		}
	}
}

func TestLimitsSetSurfacesTheRoutesRefusal(t *testing.T) {
	c, _ := stub(t, map[string]string{})
	req, _ := buildSetLimit("u", "", true, "5", false, "")
	err := runLimitsSet(c, req, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no stub") {
		t.Fatalf("err = %v, want the server's own text", err)
	}
}

func TestKeysListHitsHostedKeysAndPrintsNoValue(t *testing.T) {
	c, seen := stub(t, map[string]string{"GET /connector/hosted-keys": `{"success":true,"data":{"keys":[{"provider":"runpod","fingerprint":"sha256:0123456789abcdef","createdAt":"2026-12-15","status":"ok"}]}}`})
	var out bytes.Buffer
	if err := runKeysList(c, &out); err != nil {
		t.Fatal(err)
	}
	if (*seen)[0].Method != "GET" || (*seen)[0].Path != "/connector/hosted-keys" {
		t.Fatalf("wrong request: %+v", (*seen)[0])
	}
	if !strings.Contains(out.String(), "runpod") || !strings.Contains(out.String(), "sha256:0123456789abcdef") {
		t.Fatalf("output = %q", out.String())
	}
}

// The key is read through the prompt (stdin) and travels in the request BODY
// only: never argv, never the printed line.
func TestKeysAddReadsFieldsFromThePromptAndPostsThemInTheBody(t *testing.T) {
	c, seen := stub(t, map[string]string{
		"GET /connector/providers":    `{"success":true,"data":{"providers":[{"provider":"datacrunch","fields":[{"name":"DATACRUNCH_CLIENT_ID","label":"Client ID","secret":false},{"name":"DATACRUNCH_CLIENT_SECRET","label":"Client secret","secret":true}]}]}}`,
		"POST /connector/hosted-keys": `{"success":true,"data":{"provider":"datacrunch","fingerprint":"sha256:aaaaaaaaaaaaaaaa","createdAt":"x","status":"ok"}}`,
	})
	answers := []string{"the-client-id", "  SECRETVALUE-123  "}
	var asked []string
	var secretFlags []bool
	var out bytes.Buffer
	err := runKeysAdd(keysAddDeps{
		providers: c.ConnectorProviders,
		prompt: func(label string, secret bool) (string, error) {
			asked = append(asked, label)
			secretFlags = append(secretFlags, secret)
			v := answers[0]
			answers = answers[1:]
			return v, nil
		},
		add: c.AddHostedKey,
		out: &out,
	}, " DataCrunch ")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(asked, ",") != "Client ID,Client secret" || secretFlags[0] || !secretFlags[1] {
		t.Fatalf("prompts = %v secret=%v", asked, secretFlags)
	}
	post := (*seen)[1]
	if post.Method != "POST" || post.Path != "/connector/hosted-keys" || post.Body["provider"] != "datacrunch" {
		t.Fatalf("wrong request: %+v", post)
	}
	fields, _ := post.Body["fields"].(map[string]any)
	if fields["DATACRUNCH_CLIENT_ID"] != "the-client-id" || fields["DATACRUNCH_CLIENT_SECRET"] != "SECRETVALUE-123" {
		t.Fatalf("fields = %v", fields)
	}
	if strings.Contains(out.String(), "SECRETVALUE") {
		t.Fatalf("a key value was printed: %q", out.String())
	}
}

func TestKeysAddRefusesAnUnknownProviderAndAnEmptyFieldBeforePosting(t *testing.T) {
	c, seen := stub(t, map[string]string{
		"GET /connector/providers": `{"success":true,"data":{"providers":[{"provider":"runpod","fields":[{"name":"RUNPOD_API_KEY","secret":true}]}]}}`,
	})
	deps := keysAddDeps{providers: c.ConnectorProviders, prompt: func(string, bool) (string, error) { return "  ", nil }, add: c.AddHostedKey, out: io.Discard}
	if err := runKeysAdd(deps, "nope"); err == nil || !strings.Contains(err.Error(), "supported: runpod") {
		t.Fatalf("unknown provider err = %v", err)
	}
	if err := runKeysAdd(deps, "runpod"); err == nil || !strings.Contains(err.Error(), "is required") {
		t.Fatalf("empty field err = %v", err)
	}
	for _, r := range *seen {
		if r.Method == "POST" {
			t.Fatalf("nothing may be posted on a refusal: %+v", r)
		}
	}
}

// aq must have no flag that carries a key value (a flag value lands in shell
// history and the process list).
func TestKeysAddHasNoKeyValueFlag(t *testing.T) {
	err := keysAdd([]string{"runpod", "--key", "abc"})
	if err == nil || !strings.Contains(err.Error(), "flag provided but not defined") {
		t.Fatalf("keys add must reject a value flag, err = %v", err)
	}
}

func TestKeysRemoveDeletesThatProvider(t *testing.T) {
	c, seen := stub(t, map[string]string{"DELETE /connector/hosted-keys/runpod": `{"success":true}`})
	var out bytes.Buffer
	if err := runKeysRemove(c, " RunPod ", &out); err != nil {
		t.Fatal(err)
	}
	if (*seen)[0].Method != "DELETE" || (*seen)[0].Path != "/connector/hosted-keys/runpod" {
		t.Fatalf("wrong request: %+v", (*seen)[0])
	}
}

func TestCostsPassesThePeriodAndPrintsTheSlices(t *testing.T) {
	c, seen := stub(t, map[string]string{"GET /usage/costs": `{"success":true,"data":{"period":{"from":"2026-12-01","to":"2026-12-14"},"totals":{"gpuSeconds":7200,"costCents":250},"byProvider":[{"key":"runpod","label":null,"gpuSeconds":7200,"costCents":250}],"byMember":[],"byApiKey":[{"key":null,"label":null,"gpuSeconds":7200,"costCents":250}]}}`})
	var out bytes.Buffer
	if err := runCosts(c, "2026-12-01", "2026-12-14", false, &out); err != nil {
		t.Fatal(err)
	}
	if (*seen)[0].Path != "/usage/costs" || (*seen)[0].RawQuery != "from=2026-12-01&to=2026-12-14" {
		t.Fatalf("wrong request: %+v", (*seen)[0])
	}
	for _, want := range []string{"$2.50", "2.0 GPU-hours", "runpod", "(unattributed)", "not a bill"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestCostsOmitsAnUnsetPeriodAndEmitsJSON(t *testing.T) {
	c, seen := stub(t, map[string]string{"GET /usage/costs": `{"success":true,"data":{"period":{"from":"a","to":"b"},"totals":{"gpuSeconds":0,"costCents":0},"byProvider":[],"byMember":[],"byApiKey":[]}}`})
	var out bytes.Buffer
	if err := runCosts(c, "", "", true, &out); err != nil {
		t.Fatal(err)
	}
	if (*seen)[0].RawQuery != "" {
		t.Fatalf("an unset period must not be sent, query = %q", (*seen)[0].RawQuery)
	}
	var back map[string]any
	if err := json.Unmarshal(out.Bytes(), &back); err != nil {
		t.Fatalf("--json output is not JSON: %v", err)
	}
}

func TestCostsRefusesAMalformedDate(t *testing.T) {
	if err := costs([]string{"--from", "last week"}); err == nil || !strings.Contains(err.Error(), "YYYY-MM-DD") {
		t.Fatalf("err = %v", err)
	}
}

func TestNewVerbsAreDispatchedAndDocumented(t *testing.T) {
	for _, verb := range []string{"limits", "keys", "costs"} {
		if !strings.Contains(usageText, "\n  "+verb+" ") {
			t.Errorf("usage text does not list %q", verb)
		}
	}
	src, err := readFileString("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"limits", "keys", "costs"} {
		if !strings.Contains(src, `case "`+verb+`":`) {
			t.Errorf("main.go does not dispatch %q", verb)
		}
	}
}
