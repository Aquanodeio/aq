package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Aquanodeio/aq/internal/api"
)

// A create that got no answer may still have made a deployment: the request
// timed out, the connection dropped, or something in between answered for the
// server. Sending another one on that alone is how a wait rents two boxes. So
// every create in a wait carries one name, and an unanswered one is looked up by
// that name before anything else is sent.

const (
	// The server may take up to about half a minute after aq gave up, so an
	// absent deployment means nothing until this long has passed.
	defaultLookFor   = 60 * time.Second
	defaultLookEvery = 5 * time.Second
)

// createUnanswered reports whether err leaves open that a deployment was made.
// A refusal in the server's own envelope does not, and nor does a 5xx whose
// code names what happened.
func createUnanswered(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *api.APIError
	if !errors.As(err, &apiErr) {
		return true
	}
	return apiErr.Status >= http.StatusInternalServerError && refusalCode(apiErr) == ""
}

// refusalCode is the `code` in an error envelope's data, or "".
func refusalCode(apiErr *api.APIError) string {
	var body struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(apiErr.Data, &body) != nil {
		return ""
	}
	return body.Code
}

// await runs fn and waits for it or for Ctrl-C, whichever comes first.
func await[T any](intr <-chan os.Signal, fn func() (T, error)) (val T, err error, interrupted bool) {
	type answer struct {
		val T
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		v, err := fn()
		ch <- answer{v, err}
	}()
	select {
	case a := <-ch:
		return a.val, a.err, false
	case <-intr:
	}
	// Both may be ready: an answer already here is worth more than its absence.
	select {
	case a := <-ch:
		return a.val, a.err, true
	default:
		return val, nil, true
	}
}

// createLedger is what a wait knows about its own deployments: the one name they
// share, and which rows with that name are already accounted for.
type createLedger struct {
	name  string
	known map[int]bool
	// sure is false when rows from before this wait could not be ruled out: the
	// name is the user's and the list could not be read at the start.
	sure bool
	// doubt is set once a create was judged to have made nothing. Its row could
	// still turn up late, so every later create checks for it first.
	doubt bool
}

// newCreateLedger settles the name. A generated one is random, so nothing older
// can carry it. A name the user gave may be on older rows, which are noted by id
// rather than by time: this machine's clock and the server's can disagree.
func newCreateLedger(client *api.Client, opts upOptions) (*createLedger, error) {
	l := &createLedger{name: opts.name, known: map[int]bool{}, sure: true}
	if l.name == "" {
		b := make([]byte, 4)
		if _, err := rand.Read(b); err != nil {
			return nil, fmt.Errorf("could not generate a deployment name: %w", err)
		}
		l.name = "aq-" + hex.EncodeToString(b)
		if gpu := gpuIdentity(opts.gpuModel); gpu != "" {
			l.name = "aq-" + gpu + "-" + hex.EncodeToString(b)
		}
		return l, nil
	}
	rows, err := client.ListDeployments()
	if err != nil {
		l.sure = false
		return l, nil
	}
	for _, d := range l.fresh(rows) {
		l.known[d.ID] = true
	}
	return l, nil
}

// fresh returns the rows with this wait's name that it does not know yet.
func (l *createLedger) fresh(rows []api.Deployment) []api.Deployment {
	var out []api.Deployment
	for _, d := range rows {
		if d.ID > 0 && strings.TrimSpace(d.Name) == l.name && !l.known[d.ID] {
			out = append(out, d)
		}
	}
	return out
}

// lookUp finds out what an unanswered create did. It returns the deployment it
// made, or nil when the list was read lookFor after the create and still has
// none. Anything short of that is an error, and the run stops on it.
func (l *createLedger) lookUp(client *api.Client, opts upOptions, start time.Time, cause error) (*api.Deployment, error) {
	lookFor, every := opts.lookFor, opts.lookEvery
	if lookFor <= 0 {
		lookFor = defaultLookFor
	}
	if every <= 0 {
		every = defaultLookEvery
	}
	fmt.Fprintf(opts.errOut, "Warning: the request to rent got no clear answer (%s), so a machine may exist. Looking for deployment %q before trying again.\n", trimSentence(cause.Error()), l.name)

	began := opts.now()
	warned := false
	for {
		readAt := opts.now()
		rows, err, interrupted := await(opts.interrupt, client.ListDeployments)
		if interrupted {
			return nil, l.interruptedLooking(opts)
		}
		switch {
		case err == nil:
			found := l.fresh(rows)
			if len(found) > 1 || (len(found) == 1 && !l.sure) {
				ids := make([]string, len(found))
				for i, d := range found {
					ids[i] = fmt.Sprintf("#%d %s", d.ID, orDash(d.Status))
				}
				return nil, fmt.Errorf("the request to rent got no clear answer, and it is not known which deployment named %q it made (%s), so nothing else was tried. Check them with `aq status <id>`", l.name, strings.Join(ids, ", "))
			}
			if len(found) == 1 {
				l.known[found[0].ID] = true
				fmt.Fprintf(opts.errOut, "Found it: deployment #%d.\n", found[0].ID)
				return &found[0], nil
			}
			if readAt.Sub(began) >= lookFor {
				l.doubt = true
				return nil, nil
			}
		case !warned:
			warned = true
			fmt.Fprintf(opts.errOut, "Warning: could not read your deployments either (%s). Still looking; nothing else is rented until this is known.\n", trimSentence(err.Error()))
		}

		// An unreadable list never turns into another create. It ends only with
		// the wait's own bound, and a single try has one too.
		over := opts.retryFor > 0 && opts.now().Sub(start) > opts.retryFor
		if !opts.retryUntilUp {
			over = opts.now().Sub(began) > opts.timeout
		}
		if err != nil && over && readAt.Sub(began) >= lookFor {
			return nil, fmt.Errorf("the request to rent got no clear answer (%w) and your deployments could not be read, so a machine may exist and nothing else was tried. Look for %q in `aq ls`", cause, l.name)
		}
		select {
		case <-opts.after(every):
		case <-opts.interrupt:
			return nil, l.interruptedLooking(opts)
		}
	}
}

// late looks once for a deployment that an earlier unanswered create made after
// all. It costs nothing until there has been one.
func (l *createLedger) late(client *api.Client, opts upOptions) (*api.Deployment, error) {
	if !l.doubt {
		return nil, nil
	}
	rows, err, interrupted := await(opts.interrupt, client.ListDeployments)
	if interrupted {
		return nil, l.interruptedLooking(opts)
	}
	if err != nil {
		return nil, err
	}
	found := l.fresh(rows)
	if len(found) == 0 {
		return nil, nil
	}
	l.known[found[0].ID] = true
	fmt.Fprintf(opts.errOut, "The earlier request went through after all: deployment #%d.\n", found[0].ID)
	return &found[0], nil
}

func (l *createLedger) interruptedLooking(opts upOptions) error {
	fmt.Fprintf(opts.errOut, "Interrupted while finding out whether a request to rent went through. A box may have been created: look for %q in `aq ls`.\n", l.name)
	return &exitError{code: 130, err: errors.New("interrupted during a rent request")}
}
