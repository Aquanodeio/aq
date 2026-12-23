package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func silent(s step) step { s.silent = true; return s }

var madeNothing = step{silent: true}

// plainRetry turns the harness into `aq up --retry-until-up` with no Spot flag:
// the same rule has to hold on the older path.
func plainRetry(o *upOptions) { o.allowSpot = false }

func TestUnansweredCreateAdoptsTheBoxItMade(t *testing.T) {
	for name, mode := range map[string]func(*upOptions){"spot": spotOnly, "plain": plainRetry} {
		for _, userNamed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s named=%v", name, userNamed), func(t *testing.T) {
				// Any second create is unscripted and fails the test by itself.
				s := &marketServer{hideFor: 3}
				if name == "plain" {
					s.onDemand = []step{silent(boxUp)}
				} else {
					s.spot = []step{silent(boxUp)}
				}
				if userNamed {
					// The same name on an older, live row must not be taken for ours.
					s.older = []map[string]any{{"id": 7, "name": "my-box", "status": "ACTIVE"}}
				}
				out, err := runMarkets(t, s, func(o *upOptions) {
					mode(o)
					if !userNamed {
						o.name, o.gpuModel = "", "RTX 4090"
					}
				})
				if err != nil || len(s.creates) != 1 || !strings.Contains(out, "Found it: deployment "+firstDeployment) {
					t.Fatalf("err=%v creates=%d\n%s", err, len(s.creates), out)
				}
				if sent, _ := s.creates[0].body["name"].(string); !userNamed && !strings.HasPrefix(sent, "aq-rtx4090-") {
					t.Errorf("a wait with no --name must still send one, got %q", sent)
				}
			})
		}
	}
}

func TestUnansweredCreateThatFailedFollowsItsCode(t *testing.T) {
	s := &marketServer{spot: []step{silent(noSpot), boxUp}}
	if out, err := runMarkets(t, s, spotOnly); err != nil || len(s.creates) != 2 {
		t.Errorf("a found refusal is a refusal: err=%v creates=%d\n%s", err, len(s.creates), out)
	}
	unknown := step{silent: true, statuses: []map[string]any{statusRow("FAILED")}}
	s = &marketServer{spot: []step{unknown}, onDemand: []step{boxUp}}
	if _, err := runMarkets(t, s, nil); err == nil || len(s.creates) != 1 {
		t.Errorf("a found failure with no code stops: err=%v creates=%d", err, len(s.creates))
	}
}

func TestUnansweredCreateThatMadeNothingIsRetriedOnlyAfterTheLook(t *testing.T) {
	for name, mode := range map[string]func(*upOptions){"spot": spotOnly, "plain": plainRetry} {
		t.Run(name, func(t *testing.T) {
			s := &marketServer{spot: []step{madeNothing, boxUp}, onDemand: []step{madeNothing, boxUp}}
			out, err := runMarkets(t, s, mode)
			if err != nil || len(s.creates) != 2 {
				t.Fatalf("err=%v creates=%d\n%s", err, len(s.creates), out)
			}
			if gap := s.creates[1].at - s.creates[0].at; gap < 60*time.Second {
				t.Errorf("retried after %s, before 60s of looking", gap)
			}
			if a, b := s.creates[0].body["name"], s.creates[1].body["name"]; a != b {
				t.Errorf("one wait, one name: %v then %v", a, b)
			}
		})
	}
}

func TestCodelessServerErrorsAreUnanswered(t *testing.T) {
	for _, code := range []int{500, 502, 503, 504} {
		page := step{refuse: func(w http.ResponseWriter) { w.WriteHeader(code); fmt.Fprint(w, "<html>gateway</html>") }}
		bare := step{refuse: func(w http.ResponseWriter) { writeError(w, code, "down") }}
		for name, answer := range map[string]step{"page": page, "json": bare} {
			t.Run(fmt.Sprintf("%d %s", code, name), func(t *testing.T) {
				s := &marketServer{onDemand: []step{answer, boxUp}}
				_, err := runMarkets(t, s, plainRetry)
				if err != nil || len(s.creates) != 2 || s.creates[1].at-s.creates[0].at < 60*time.Second {
					t.Errorf("err=%v creates=%+v", err, s.creates)
				}
			})
		}
	}
	// A 503 whose code says the account could not be read made nothing.
	s := &marketServer{onDemand: []step{{refuse: unreadAccount("timeout")}, boxUp}}
	if _, err := runMarkets(t, s, plainRetry); err != nil || s.creates[1].at-s.creates[0].at > defaultRetryGap {
		t.Errorf("a coded 503 is retried at today's pace: err=%v creates=%+v", err, s.creates)
	}
}

func TestUnreadableListNeverLeadsToAnotherCreate(t *testing.T) {
	for name, mode := range map[string]func(*upOptions){"spot": spotOnly, "plain": plainRetry} {
		t.Run(name, func(t *testing.T) {
			s := &marketServer{spot: []step{madeNothing}, onDemand: []step{madeNothing}}
			s.listDown = func(n int) bool { return n > 1 }
			_, err := runMarkets(t, s, func(o *upOptions) { mode(o); o.retryFor = 20 * time.Minute })
			if err == nil || len(s.creates) != 1 || !strings.Contains(err.Error(), "a machine may exist") || strings.Contains(err.Error(), noOfferMatches) {
				t.Errorf("err=%v creates=%d", err, len(s.creates))
			}
			if s.lists < 100 {
				t.Errorf("gave up looking after %d reads", s.lists)
			}
		})
	}
	// Down for ten minutes, then back: the box is found, not doubled.
	s := &marketServer{spot: []step{silent(boxUp)}}
	s.listDown = func(n int) bool { return n > 1 && n < 120 }
	if _, err := runMarkets(t, s, spotOnly); err != nil || len(s.creates) != 1 {
		t.Errorf("err=%v creates=%d", err, len(s.creates))
	}
}

func TestUserNameWithNoBaselineIsNotGuessed(t *testing.T) {
	s := &marketServer{spot: []step{madeNothing}, older: []map[string]any{{"id": 7, "name": "my-box", "status": "ACTIVE"}}}
	s.listDown = func(n int) bool { return n == 1 }
	_, err := runMarkets(t, s, spotOnly)
	if err == nil || len(s.creates) != 1 || !strings.Contains(err.Error(), fmt.Sprintf("#%d ACTIVE", 7)) {
		t.Errorf("an old row must be neither adopted nor ignored: err=%v creates=%d", err, len(s.creates))
	}
}

func TestLateDeploymentIsFoundBeforeTheNextCreate(t *testing.T) {
	// Judged not created after 60s of looking, then it turns up.
	s := &marketServer{spot: []step{silent(boxUp)}, hideFor: 14}
	out, err := runMarkets(t, s, spotOnly)
	if err != nil || len(s.creates) != 1 || !strings.Contains(out, "went through after all") {
		t.Errorf("err=%v creates=%d\n%s", err, len(s.creates), out)
	}
}

func TestInterruptWhileLookingNamesWhatToLookFor(t *testing.T) {
	intr := make(chan os.Signal, 1)
	s := &marketServer{spot: []step{madeNothing}}
	s.listDown = func(n int) bool {
		if n == 4 {
			intr <- os.Interrupt
		}
		return false
	}
	out, err := runMarkets(t, s, func(o *upOptions) { spotOnly(o); o.interrupt = intr })
	if exitCodeOf(err) != 130 || len(s.creates) != 1 || !strings.Contains(out, "A box may have been created: look for \"my-box\"") {
		t.Errorf("err=%v creates=%d\n%s", err, len(s.creates), out)
	}
}
