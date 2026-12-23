package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Aquanodeio/aq/internal/config"
)

// testClock only moves when something waits on it, so every gap is exact.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *testClock) after(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	ch := make(chan time.Time, 1)
	ch <- c.t
	return ch
}

// firstDeployment is how aq prints the deployment marketServer makes first.
var firstDeployment = fmt.Sprintf("#%d", 101)

// step is one scripted answer to a create: a refusal, or the statuses the
// deployment it makes goes through (the last repeats).
//
// silent makes the deployment and then drops the connection, which is what a
// client timeout or a dead proxy looks like from here. Silent with no statuses
// made nothing.
type step struct {
	refuse   func(http.ResponseWriter)
	statuses []map[string]any
	silent   bool
}

func statusRow(status string, extra ...any) map[string]any {
	row := map[string]any{"status": status}
	for i := 0; i+1 < len(extra); i += 2 {
		row[extra[i].(string)] = extra[i+1]
	}
	return row
}

// unreadable answers a status poll with an HTTP error instead of a row.
func unreadable(code int) map[string]any { return map[string]any{"http": code} }

var (
	noSpot   = step{statuses: []map[string]any{statusRow("PENDING"), statusRow("FAILED", "fail_code", "no_spot_capacity", "fail_reason", "AWS had no Spot L4 free.")}}
	noDemand = step{refuse: refusal409("no_capacity", "No box is free right now.")}
	boxUp    = step{statuses: []map[string]any{statusRow("PENDING"), statusRow("ACTIVE", "provider_list_price_per_hour", 0.41)}}
)

func failedWith(code string) step {
	return step{statuses: []map[string]any{statusRow("FAILED", "fail_code", code, "fail_reason", "AWS said "+code+".")}}
}

func accountRefused(reason string) step {
	return step{refuse: func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		fmt.Fprintf(w, `{"success":false,"error":"AWS said %s.","data":{"code":"account_refused","refusal":%q}}`, reason, reason)
	}}
}

// spotIn is one Spot row of the team's own account.
func spotIn(region, level string, price float64) string {
	return fmt.Sprintf(`{"gpuShortName":"L4","gpuCount":1,"provider":"aws","type":"spot","location_id":%q,"availabilityLevel":%q,"price":%v}`, region, level, price)
}

type create struct {
	spot bool
	at   time.Duration // since the start
	body map[string]any
}

// marketServer scripts each market separately and fails the test the moment a
// create arrives while an earlier deployment is not known to be dead.
type marketServer struct {
	t                *testing.T
	clock            *testClock
	start            time.Time
	spot, onDemand   []step
	mu               sync.Mutex
	creates          []create
	deployments      map[int][]map[string]any
	polls            map[int]int
	open             int // the deployment whose end has not been served yet
	onStatus, onPost func(n int)
	older            []map[string]any // rows from before this run
	hideFor          int              // list reads before a silent deployment shows
	listDown         func(n int) bool // whether the nth list read fails
	lists            int
	// feed answers the nth read of the team's feed; nil serves one Spot region.
	feed  func(n int) (string, int)
	feeds int
}

func (s *marketServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var id int
	switch {
	case r.URL.Path == "/settings/ssh-keys":
		writeData(w, []map[string]any{{"id": "k1", "name": "x", "public_key": "ssh-ed25519 AAAA x"}})
	case r.URL.Path == "/deployments/up":
		if s.open != 0 {
			s.t.Errorf("a create was sent while deployment %d could still be a box", s.open)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			s.t.Error(err)
		}
		spot, present := body["spot"]
		if present && spot != true {
			s.t.Errorf("spot must be true or absent, got %v", spot)
		}
		s.creates = append(s.creates, create{spot: present, at: s.clock.now().Sub(s.start), body: body})
		if s.onPost != nil {
			s.onPost(len(s.creates))
		}
		script := &s.onDemand
		if present {
			script = &s.spot
		}
		if len(*script) == 0 {
			s.t.Errorf("unscripted create, spot=%v", present)
			writeError(w, http.StatusTeapot, "unscripted")
			return
		}
		next := (*script)[0]
		if len(*script) > 1 {
			*script = (*script)[1:]
		}
		if next.refuse != nil {
			next.refuse(w)
			return
		}
		id = 100 + len(s.creates)
		if len(next.statuses) > 0 {
			s.deployments[id], s.open = next.statuses, id
		}
		if next.silent {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				s.t.Error(err)
				return
			}
			conn.Close()
			return
		}
		writeData(w, map[string]any{"deploymentId": id, "status": "PENDING"})
	case r.URL.Path == "/marketplace/cached":
		s.feeds++
		if s.feeds > 2000 {
			// A wait that never ends would spin the fake clock until go test dies.
			s.t.Error("the wait did not end")
			s.spot, s.onDemand = []step{boxUp}, []step{boxUp}
		}
		body, code := feedBody(accountFeed, spotIn("eu-west-1", "HIGH", 0.41)), 0
		if s.feed != nil && s.feeds <= 2000 {
			body, code = s.feed(s.feeds)
		}
		if code != 0 {
			writeError(w, code, "feed down")
			return
		}
		fmt.Fprint(w, body)
	case r.URL.Path == "/deployments":
		s.lists++
		if s.listDown != nil && s.listDown(s.lists) {
			writeError(w, http.StatusInternalServerError, "list down")
			return
		}
		rows := append([]map[string]any{}, s.older...)
		if s.hideFor > 0 {
			s.hideFor--
			writeData(w, rows)
			return
		}
		for id, script := range s.deployments {
			row := map[string]any{"id": id, "name": s.creates[id-101].body["name"]}
			for k, v := range script[min(s.polls[id], len(script)-1)] {
				row[k] = v
			}
			if row["status"] == "FAILED" && row["fail_code"] != nil {
				s.open = 0
			}
			rows = append(rows, row)
		}
		writeData(w, rows)
	default:
		if n, _ := fmt.Sscanf(r.URL.Path, "/deployments/%d/status", &id); n != 1 {
			writeData(w, []any{})
			return
		}
		rows := s.deployments[id]
		row := rows[min(s.polls[id], len(rows)-1)]
		s.polls[id]++
		if s.onStatus != nil {
			s.onStatus(s.polls[id])
		}
		if code, ok := row["http"].(int); ok {
			writeError(w, code, "cannot read")
			return
		}
		if row["status"] == "FAILED" && row["fail_code"] != nil {
			s.open = 0
		}
		writeData(w, map[string]any{"deploymentId": id, "status": row["status"], "deployment": row})
	}
}

func runMarkets(t *testing.T, s *marketServer, mutate func(*upOptions)) (string, error) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	writeFakePubKey(t, "ssh-ed25519 AAAA x")
	s.t, s.clock, s.start = t, &testClock{t: time.Unix(1_700_000_000, 0)}, time.Unix(1_700_000_000, 0)
	s.deployments, s.polls = map[int][]map[string]any{}, map[int]int{}
	srv := httptest.NewServer(s)
	defer srv.Close()
	var out bytes.Buffer
	opts := upOptions{
		cred: &config.Credential{APIURL: srv.URL, Token: "aq_sk_test", TeamID: "team-1"},
		out:  &out, errOut: &out, name: "my-box",
		allowSpot: true, retryUntilUp: true,
		now: s.clock.now, after: s.clock.after, pollInterval: time.Second,
		interrupt: make(chan os.Signal),
	}
	if mutate != nil {
		mutate(&opts)
	}
	err := runUp(opts)
	return out.String(), err
}

func (s *marketServer) times(spot bool) []time.Duration {
	var out []time.Duration
	for _, c := range s.creates {
		if c.spot == spot {
			out = append(out, c.at)
		}
	}
	return out
}

func spotOnly(o *upOptions) { o.allowSpot, o.spot = false, true }

func TestAllowSpotTriesSpotFirstThenOnDemandWithoutRetry(t *testing.T) {
	once := func(o *upOptions) { o.retryUntilUp = false }

	s := &marketServer{spot: []step{noSpot}, onDemand: []step{boxUp}}
	out, err := runMarkets(t, s, once)
	if err != nil || len(s.creates) != 2 || !s.creates[0].spot || s.creates[1].spot {
		t.Fatalf("err=%v creates=%+v\n%s", err, s.creates, out)
	}
	if !strings.HasSuffix(out, "Rented on-demand at 0.4100 USD/hr.\n") {
		t.Errorf("last line must name the market and the price:\n%s", out)
	}

	s = &marketServer{spot: []step{boxUp}}
	out, err = runMarkets(t, s, once)
	if err != nil || len(s.creates) != 1 || !strings.HasSuffix(out, "Rented Spot at 0.4100 USD/hr.\n") {
		t.Errorf("Spot granted must end it: err=%v creates=%+v\n%s", err, s.creates, out)
	}

	s = &marketServer{spot: []step{noSpot}, onDemand: []step{noDemand}}
	_, err = runMarkets(t, s, once)
	if err == nil || len(s.creates) != 2 || !strings.Contains(err.Error(), "No box is free") {
		t.Errorf("one pass means one try each: err=%v creates=%+v", err, s.creates)
	}
}

func TestSpotRefusalKeepsWaitingAtItsOwnPace(t *testing.T) {
	s := &marketServer{spot: []step{noSpot, noSpot, boxUp}}
	out, err := runMarkets(t, s, spotOnly)
	if err != nil || len(s.creates) != 3 {
		t.Fatalf("err=%v creates=%+v\n%s", err, s.creates, out)
	}
	if !strings.Contains(out, "reason=no_spot_capacity") || !strings.HasSuffix(out, "Rented Spot at 0.4100 USD/hr.\n") {
		t.Errorf("out:\n%s", out)
	}
	at := s.times(true)
	for i := 1; i < len(at); i++ {
		if gap := at[i] - at[i-1]; gap < defaultSpotEvery || gap > defaultSpotEvery+10*time.Second {
			t.Errorf("Spot tries %d and %d are %s apart, want about %s", i, i+1, gap, defaultSpotEvery)
		}
	}
	for _, c := range s.creates {
		if c.body["name"] != "my-box" {
			t.Errorf("every try must carry the same name, got %v", c.body["name"])
		}
	}
}

func TestAllowSpotPacesEachMarketSeparately(t *testing.T) {
	s := &marketServer{spot: []step{noSpot}, onDemand: []step{noDemand}}
	_, err := runMarkets(t, s, func(o *upOptions) { o.retryFor = 10 * time.Minute })
	if err == nil || !strings.HasPrefix(err.Error(), "no offer matches after ") || !strings.HasSuffix(err.Error(), "nothing was rented") || exitCodeOf(err) != exitFailure {
		t.Fatalf("the bounded end must keep today's wording and code: %v", err)
	}
	if n := len(s.times(true)); n < 4 || n > 6 {
		t.Errorf("%d Spot tries in 10m, want about 5", n)
	}
	if n := len(s.times(false)); n < 17 || n > 21 {
		t.Errorf("%d on-demand tries in 10m, want about 20", n)
	}
	if last := s.creates[len(s.creates)-1].at; last > 10*time.Minute {
		t.Errorf("a try was sent after --retry-for: %s", last)
	}
}

func TestSpotEveryIsHonoured(t *testing.T) {
	s := &marketServer{spot: []step{noSpot, noSpot, boxUp}}
	_, err := runMarkets(t, s, func(o *upOptions) { spotOnly(o); o.spotEvery = 10 * time.Minute })
	if at := s.times(true); err != nil || at[1]-at[0] < 10*time.Minute {
		t.Errorf("err=%v times=%v", err, at)
	}
}

func TestAMarketThatCannotClearIsDroppedOnce(t *testing.T) {
	for _, code := range []string{"quota", "permission_missing", "spot_role_missing"} {
		for name, refusal := range map[string]step{"failed row": failedWith(code), "409": accountRefused(code)} {
			t.Run(code+" as "+name, func(t *testing.T) {
				s := &marketServer{spot: []step{refusal}, onDemand: []step{noDemand, noDemand, noDemand, noDemand, noDemand, boxUp}}
				out, err := runMarkets(t, s, nil)
				if err != nil || len(s.times(true)) != 1 || len(s.times(false)) != 6 {
					t.Fatalf("err=%v creates=%+v\n%s", err, s.creates, out)
				}
				// The market's own end repeats the region's reason, so quota has two lines.
				want := 1
				if code == "quota" {
					want = 2
				}
				if strings.Count(out, "AWS said "+code) != want {
					t.Errorf("want the reason %d time(s):\n%s", want, out)
				}

				s = &marketServer{spot: []step{refusal}}
				_, err = runMarkets(t, s, spotOnly)
				if err == nil || !strings.Contains(err.Error(), "AWS said "+code) || len(s.creates) != 1 {
					t.Errorf("--spot has no other market, so it must stop with the reason: %v", err)
				}
			})
		}
	}
}

func TestBothMarketsOutStops(t *testing.T) {
	s := &marketServer{spot: []step{noSpot, failedWith("quota")}, onDemand: []step{noDemand, accountRefused("quota")}}
	out, err := runMarkets(t, s, nil)
	if err == nil || !strings.Contains(err.Error(), "AWS said quota") || len(s.times(true)) != 2 || len(s.times(false)) != 2 {
		t.Errorf("err=%v creates=%+v\n%s", err, s.creates, out)
	}
}

// Rule: never two boxes. An ending that does not prove nothing was rented stops
// the run. marketServer itself fails the test on any create after one.
func TestUnknownEndingNeverRentsAgain(t *testing.T) {
	for name, row := range map[string]map[string]any{
		"failed, no code":      statusRow("FAILED", "fail_reason", "We lost contact."),
		"failed, unknown code": statusRow("FAILED", "fail_code", "brand_new"),
		"closed":               statusRow("CLOSED"),
	} {
		for _, retry := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s retry=%v", name, retry), func(t *testing.T) {
				s := &marketServer{spot: []step{{statuses: []map[string]any{statusRow("PENDING"), row}}}, onDemand: []step{boxUp}}
				_, err := runMarkets(t, s, func(o *upOptions) { o.retryUntilUp = retry })
				if err == nil || len(s.creates) != 1 || !strings.Contains(err.Error(), "not known whether a machine was rented") || !strings.Contains(err.Error(), firstDeployment) {
					t.Errorf("err=%v creates=%d", err, len(s.creates))
				}
			})
		}
	}
}

func TestUnreadableStatusIsReadAgainNotRentedOver(t *testing.T) {
	bad := []map[string]any{unreadable(500), unreadable(404), unreadable(401), unreadable(429), unreadable(503)}
	s := &marketServer{
		spot:     []step{{statuses: append(bad, noSpot.statuses...)}},
		onDemand: []step{boxUp},
	}
	out, err := runMarkets(t, s, nil)
	if err != nil || len(s.creates) != 2 || s.polls[101] != 7 {
		t.Fatalf("err=%v creates=%d polls=%v\n%s", err, len(s.creates), s.polls, out)
	}
	if strings.Count(out, "could not read deployment "+firstDeployment) != 1 {
		t.Errorf("want one warning naming the deployment:\n%s", out)
	}

	s = &marketServer{spot: []step{{statuses: []map[string]any{unreadable(500)}}}, onDemand: []step{boxUp}}
	_, err = runMarkets(t, s, nil)
	if err == nil || len(s.creates) != 1 || !strings.Contains(err.Error(), "aq status 101") {
		t.Errorf("a status that never reads must stop and name the deployment: %v, creates=%d", err, len(s.creates))
	}
}

func TestPaymentRequiredStopsAtOnce(t *testing.T) {
	pay := step{refuse: func(w http.ResponseWriter) { writeError(w, http.StatusPaymentRequired, "top up") }}
	s := &marketServer{spot: []step{pay}, onDemand: []step{boxUp}}
	if _, err := runMarkets(t, s, nil); err == nil || len(s.creates) != 1 {
		t.Errorf("err=%v creates=%d", err, len(s.creates))
	}
}

func TestInterruptDuringASpotTryNamesTheDeployment(t *testing.T) {
	intr := make(chan os.Signal, 1)
	s := &marketServer{spot: []step{{statuses: []map[string]any{statusRow("PENDING")}}}, onDemand: []step{boxUp}}
	s.onStatus = func(n int) {
		if n == 3 {
			intr <- os.Interrupt
		}
	}
	out, err := runMarkets(t, s, func(o *upOptions) { o.interrupt = intr })
	if exitCodeOf(err) != 130 || len(s.creates) != 1 || !strings.Contains(out, "deployment "+firstDeployment+" (Spot)") || !strings.Contains(out, "A box may have been created") {
		t.Errorf("err=%v creates=%d\n%s", err, len(s.creates), out)
	}
}

func TestInterruptBetweenTriesSaysNothingWasRented(t *testing.T) {
	intr := make(chan os.Signal, 1)
	s := &marketServer{spot: []step{noSpot}}
	out, err := runMarkets(t, s, func(o *upOptions) {
		spotOnly(o)
		o.interrupt = intr
		tick := o.after
		o.after = func(d time.Duration) <-chan time.Time {
			if d > time.Minute { // the wait between tries, not a status poll
				intr <- os.Interrupt
				return nil
			}
			return tick(d)
		}
	})
	if exitCodeOf(err) != 130 || !strings.Contains(out, "Nothing was rented") {
		t.Errorf("err=%v\n%s", err, out)
	}
}

func TestCouldNotLookIsNeverReportedAsNoOffer(t *testing.T) {
	blind := step{refuse: unreadAccount("timeout")}
	s := &marketServer{spot: []step{noSpot}, onDemand: []step{blind}}
	_, err := runMarkets(t, s, func(o *upOptions) { o.retryFor = 5 * time.Minute })
	if err == nil || strings.Contains(err.Error(), noOfferMatches) || exitCodeOf(asAccountFeedUnavailable(err)) != exitAccountFeedUnavailable {
		t.Errorf("one market was never seen, so 'no offer' is not known: %v", err)
	}
}

func TestServerSaysWhichMarketWasRented(t *testing.T) {
	s := &marketServer{onDemand: []step{{statuses: []map[string]any{statusRow("ACTIVE", "spot", true)}}}, spot: []step{noSpot}}
	out, err := runMarkets(t, s, nil)
	if err != nil || !strings.HasSuffix(out, "Rented Spot at a price the server has not reported.\n") {
		t.Errorf("err=%v\n%s", err, out)
	}
}

func TestPlainUpAndPlainRetryDoNotUseTheMarketLoop(t *testing.T) {
	for _, o := range []upOptions{{}, {retryUntilUp: true}, {spot: true}} {
		if o.usesMarkets() {
			t.Errorf("%+v must keep the plain path", o)
		}
	}
}

func TestMarketFlagRefusals(t *testing.T) {
	cases := []struct {
		args string
		want string
	}{
		{"", ""},
		{"--allow-spot", ""},
		{"--spot --retry-until-up --spot-every=30s", ""},
		{"--spot --allow-spot", "--spot and --allow-spot cannot be combined"},
		{"--spot-every=5m --retry-until-up", "--spot-every only applies"},
		{"--spot-every=5m --spot", "--spot-every only applies"},
		{"--spot --retry-until-up --spot-every=29s", "at least 30s"},
	}
	for _, c := range cases {
		fs := flag.NewFlagSet("up", flag.ContinueOnError)
		spot, allow, retry := fs.Bool("spot", false, ""), fs.Bool("allow-spot", false, ""), fs.Bool("retry-until-up", false, "")
		every := fs.Duration("spot-every", defaultSpotEvery, "")
		if err := fs.Parse(strings.Fields(c.args)); err != nil {
			t.Fatal(err)
		}
		err := validateMarketFlags(fs, *spot, *allow, *retry, *every)
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%q: got %v, want %q", c.args, err, c.want)
		}
	}
	if err := up([]string{"--spot", "--allow-spot"}); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Errorf("aq up itself must refuse the pair: %v", err)
	}
	if err := up([]string{"--when-available", "--gpu", "L4", "--max-price", "1", "--allow-spot"}); err == nil || !strings.Contains(err.Error(), "--allow-spot") {
		t.Errorf("aq up itself must refuse --allow-spot on a queued box: %v", err)
	}
}

func TestAllowSpotSaysWhenAWSOnDemandIsLeftOut(t *testing.T) {
	const line = "AWS on-demand is tried only with --provider aws."
	cases := map[string]struct {
		mutate func(*upOptions)
		want   int
	}{
		"nothing named":  {nil, 1},
		"provider named": {func(o *upOptions) { o.provider = "aws" }, 0},
		"region named":   {func(o *upOptions) { o.region = "eu-west-1" }, 0},
		"--spot":         {spotOnly, 0},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := &marketServer{spot: []step{boxUp}}
			out, err := runMarkets(t, s, c.mutate)
			if err != nil || strings.Count(out, line) != c.want {
				t.Errorf("err=%v, want the line %d time(s):\n%s", err, c.want, out)
			}
		})
	}
}
