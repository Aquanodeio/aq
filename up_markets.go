package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/Aquanodeio/aq/internal/api"
)

// `aq up` with --spot --retry-until-up, or with --allow-spot, asks one or two
// markets for the same box: Spot first, then on-demand.
//
// On-demand is claimed before the server creates anything, so its refusal is a
// plain 409. Spot cannot be claimed: the create is accepted and the deployment
// ends FAILED a little later with a fail_code. So every accepted create here is
// followed to its end before anything else is asked for.
//
// The one rule all of this serves is NEVER TWO BOXES. A new request goes out
// only after the previous one was refused, or its deployment is FAILED with a
// code that means nothing was rented. Every other ending is unknown and stops.

const (
	defaultSpotEvery = 2 * time.Minute
	minSpotEvery     = 30 * time.Second
	// slowCreate is how long an accepted create may stay unsettled before its
	// number is printed. A Spot refusal comes sooner, and one line per refused
	// try would bury the wait lines.
	slowCreate = 30 * time.Second
)

// Failure codes a deployment row carries when the customer's own account
// refused the machine. All of them mean nothing was rented.
const (
	failNoCapacity     = "no_capacity"
	failNoSpotCapacity = "no_spot_capacity"
)

// marketStopCodes are refusals waiting cannot clear. They speak for one market
// only: Spot and on-demand have separate quotas, and only Spot needs its role.
var marketStopCodes = map[string]bool{
	"quota": true, "permission_missing": true, "spot_role_missing": true, "disabled": true,
}

// validateMarketFlags refuses the combinations of --spot, --allow-spot and
// --spot-every that contradict each other or would do nothing.
func validateMarketFlags(fs *flag.FlagSet, spot, allowSpot, retryUntilUp bool, spotEvery time.Duration) error {
	if spot && allowSpot {
		return errors.New("--spot and --allow-spot cannot be combined: --spot rents only Spot, --allow-spot tries Spot first and then on-demand")
	}
	if !isFlagSet(fs, "spot-every") {
		return nil
	}
	if !retryUntilUp || !(spot || allowSpot) {
		return errors.New("--spot-every only applies with --retry-until-up and one of --spot or --allow-spot")
	}
	if spotEvery < minSpotEvery {
		return fmt.Errorf("--spot-every must be at least %s: every refused Spot try leaves a failed deployment in your list", minSpotEvery)
	}
	return nil
}

// usesMarkets reports whether this `aq up` needs the loop below. Everything
// else keeps the plain path in runUp.
func (o upOptions) usesMarkets() bool {
	return o.allowSpot || (o.spot && o.retryUntilUp)
}

// market is one of the two ways to rent, with its own pace.
type market struct {
	name    string // "Spot" or "on-demand"
	spot    bool
	gap     time.Duration
	due     time.Time // not before
	dropped bool

	lastReport time.Time
	lastReason string
	lastErr    error
	couldLook  bool // the last answer was about supply, not a failure to look
}

// tryKind is what one finished try means for the next.
type tryKind int

const (
	tryRented     tryKind = iota // the box is up
	tryRefused                   // nothing rented; waiting may help
	tryCouldNot                  // nothing rented; the server could not look
	tryMarketStop                // nothing rented; waiting will not help this market
	tryStop                      // anything else: stop everything
)

type tryResult struct {
	kind   tryKind
	dep    api.Deployment
	reason string
	err    error
	noRow  bool // this try left no deployment behind
}

// rentAcrossMarkets asks the markets in turn until one rents, and returns the
// running deployment and the market it came from.
func rentAcrossMarkets(client *api.Client, opts upOptions, req api.UpRequest, ledger *createLedger) (api.Deployment, string, error) {
	gap, every, spotGap := opts.retryGap, opts.retryReportEvery, opts.spotEvery
	if gap <= 0 {
		gap = defaultRetryGap
	}
	if every <= 0 {
		every = defaultRetryReportEvery
	}
	if spotGap <= 0 {
		spotGap = defaultSpotEvery
	}
	if opts.interrupt == nil {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, os.Interrupt)
		defer signal.Stop(ch)
		opts.interrupt = ch
	}

	start := opts.now()
	// Order is the tie-break: Spot goes first whenever both are due.
	markets := []*market{{name: "Spot", spot: true, gap: spotGap, due: start}}
	if opts.allowSpot {
		markets = append(markets, &market{name: "on-demand", gap: gap, due: start})
	}

	// One pass leaves the region to the server, like a plain `aq up --spot`.
	rotate := opts.retryUntilUp && opts.region == ""
	rotation := newSpotRotation()

	attempts := 0
	for {
		m := nextMarket(markets)
		if wait := m.due.Sub(opts.now()); wait > 0 {
			select {
			case <-opts.after(wait):
			case <-opts.interrupt:
				fmt.Fprintf(opts.errOut, "Stopped after %d attempts over %s. Nothing was rented.\n", attempts, roundElapsed(opts.now().Sub(start)))
				return api.Deployment{}, "", &exitError{code: 130, err: errors.New("interrupted while waiting for supply")}
			}
		}

		attempts++
		// Rebuilt every time: a region chosen for Spot must not follow the
		// request over to on-demand.
		req.Spot, req.Region = m.spot, opts.region
		var region *spotRegion
		var res tryResult
		if m.spot && rotate {
			region, res = rotation.pick(client, opts, attempts)
		}
		if m.spot && opts.retryUntilUp && opts.region != "" {
			fmt.Fprintf(opts.errOut, "Trying Spot in %s...\n", opts.region)
		}
		if region != nil {
			req.Region = region.code
			fmt.Fprintf(opts.errOut, "Trying Spot %s in %s ($%s/hr)...\n", region.gpu, region.code, formatPrice(region.price))
		}
		if region != nil || !(m.spot && rotate) {
			res = tryMarket(client, opts, req, m, attempts, ledger, start)
		}
		m.due = opts.now().Add(m.gap)
		if res.noRow {
			m.due = opts.now().Add(gap)
		}
		m.lastErr, m.couldLook = res.err, res.kind != tryCouldNot
		regionOut := region != nil && rotation.refused(region.code, res)
		if regionOut {
			fmt.Fprintf(opts.errOut, "Leaving %s out from now on: %s\n", region.code, endSentence(res.err.Error()))
			res.kind = tryRefused
		}

		switch res.kind {
		case tryRented:
			return res.dep, m.name, nil
		case tryStop:
			return api.Deployment{}, "", res.err
		case tryMarketStop:
			m.dropped = true
			if nextMarket(markets) == nil {
				return api.Deployment{}, "", fmt.Errorf("could not start deployment: %w", res.err)
			}
			fmt.Fprintf(opts.errOut, "%s is out, waiting will not clear this: %s Still trying %s.\n", m.name, endSentence(res.err.Error()), nextMarket(markets).name)
			continue
		}

		if !opts.retryUntilUp {
			// One pass: each market gets one try.
			if m.spot && opts.allowSpot {
				what := "No Spot machine"
				if res.kind == tryCouldNot {
					what = "Could not look for a Spot machine"
				}
				fmt.Fprintf(opts.errOut, "%s: %s Trying on-demand.\n", what, endSentence(res.err.Error()))
				m.dropped = true
				continue
			}
			return api.Deployment{}, "", fmt.Errorf("could not start deployment: %w", res.err)
		}

		elapsed := opts.now().Sub(start)
		if opts.retryFor > 0 && nextMarket(markets).due.Sub(start) > opts.retryFor {
			for _, live := range markets {
				if !live.dropped && live.lastErr != nil && !live.couldLook {
					return api.Deployment{}, "", couldNotLookEnd(attempts, elapsed, live.lastErr)
				}
			}
			return api.Deployment{}, "", noOfferEnd(attempts, elapsed, res.reason, res.err)
		}
		if regionOut {
			continue // its own line said it already
		}
		if m.lastReport.IsZero() || opts.now().Sub(m.lastReport) >= every || (res.reason != "" && res.reason != m.lastReason) {
			m.lastReport, m.lastReason = opts.now(), res.reason
			if res.kind == tryCouldNot {
				fmt.Fprintf(opts.errOut, "Warning: the server could not look at supply (attempt %d, %s elapsed, market=%s%s): %s. Trying %s again every %s.\n",
					attempts, roundElapsed(elapsed), m.name, reasonSuffix(res.reason), trimSentence(res.err.Error()), m.name, m.gap)
			} else {
				bound := "until a box is up"
				if opts.retryFor > 0 {
					bound = "for up to " + opts.retryFor.String()
				}
				fmt.Fprintf(opts.errOut, "Waiting for supply (attempt %d, %s elapsed, market=%s%s): %s Trying %s every %s %s; Ctrl-C to stop.\n",
					attempts, roundElapsed(elapsed), m.name, reasonSuffix(res.reason), endSentence(res.err.Error()), m.name, m.gap, bound)
			}
		}
	}
}

// nextMarket is the live market due soonest, or nil when none is left.
func nextMarket(markets []*market) *market {
	var next *market
	for _, m := range markets {
		if !m.dropped && (next == nil || m.due.Before(next.due)) {
			next = m
		}
	}
	return next
}

// tryMarket sends one create and, when the server accepts it, follows that
// deployment until it runs or ends. It returns only once the outcome is known,
// or stops the run when it cannot be.
func tryMarket(client *api.Client, opts upOptions, req api.UpRequest, m *market, attempt int, ledger *createLedger, start time.Time) tryResult {
	if dep, err := ledger.late(client, opts); err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			return tryResult{kind: tryStop, err: err}
		}
		return tryResult{kind: tryCouldNot, noRow: true, err: err}
	} else if dep != nil {
		return followFound(client, opts, *dep, m)
	}

	res, err, interrupted := await(opts.interrupt, func() (*api.UpResult, error) { return client.Up(req) })
	if res != nil {
		ledger.known[res.DeploymentID] = true
	}
	switch {
	case interrupted && res != nil:
		return interruptedPlacing(opts, res.DeploymentID, m)
	case interrupted:
		return tryResult{kind: tryStop, err: interruptedMidPost(opts.errOut, attempt)}
	case err == nil:
		return settleDeployment(client, opts, res.DeploymentID, m)
	case !createUnanswered(err):
		return classifyRefusal(err)
	}
	dep, lookErr := ledger.lookUp(client, opts, start, err)
	switch {
	case lookErr != nil:
		return tryResult{kind: tryStop, err: lookErr}
	case dep == nil:
		return tryResult{kind: tryCouldNot, noRow: true, err: err}
	}
	return followFound(client, opts, *dep, m)
}

// followFound treats a deployment found by name exactly like one the server
// answered with.
func followFound(client *api.Client, opts upOptions, dep api.Deployment, m *market) tryResult {
	if isClosedStatus(dep.Status) {
		return classifyEnded(dep)
	}
	return settleDeployment(client, opts, dep.ID, m)
}

// classifyRefusal reads the answer to a create that made no deployment.
func classifyRefusal(err error) tryResult {
	switch {
	case isCodelessConflict(err):
		return tryResult{kind: tryRefused, reason: refusalReason(err), err: err, noRow: true}
	case isCouldNotLook(err):
		_, reason, _ := accountFeedReason(err)
		return tryResult{kind: tryCouldNot, reason: reason, err: err, noRow: true}
	case isAccountRefusal(err):
		return tryResult{kind: tryMarketStop, reason: refusalReason(err), err: err}
	}
	// A 402 or any other coded refusal is about the request, not one market.
	return tryResult{kind: tryStop, err: fmt.Errorf("could not start deployment: %w", err)}
}

// isAccountRefusal is the server's 409 for a refusal the customer's own account
// gave and waiting cannot clear.
func isAccountRefusal(err error) bool {
	var apiErr *api.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		return false
	}
	var body struct {
		Code string `json:"code"`
	}
	return json.Unmarshal(apiErr.Data, &body) == nil && body.Code == "account_refused" && marketStopCodes[refusalReason(err)]
}

// interruptedPlacing reports a Ctrl-C after a create was accepted.
func interruptedPlacing(opts upOptions, id int, m *market) tryResult {
	fmt.Fprintf(opts.errOut, "Interrupted while deployment #%d (%s) was being placed. A box may have been created: check `aq status %d`, and `aq down %d` to end it.\n", id, m.name, id, id)
	return tryResult{kind: tryStop, err: &exitError{code: 130, err: fmt.Errorf("interrupted while deployment #%d was being placed", id)}}
}

// settleDeployment follows one accepted create until it is running or ended.
//
// A status that cannot be read says nothing about the box, whatever the error,
// so it is read again and never answered with another create.
func settleDeployment(client *api.Client, opts upOptions, id int, m *market) tryResult {
	created := opts.now()
	deadline := created.Add(opts.timeout)
	announced, warned := false, false
	announce := func() {
		if !announced {
			announced = true
			fmt.Fprintf(opts.out, "Deployment #%d created (%s). Provisioning (this can take a few minutes)...\n", id, m.name)
		}
	}

	for {
		res, err, interrupted := await(opts.interrupt, func() (*api.DeploymentStatusResult, error) { return client.DeploymentStatus(id) })
		if interrupted {
			return interruptedPlacing(opts, id, m)
		}

		if err != nil {
			if !warned {
				warned = true
				fmt.Fprintf(opts.errOut, "Warning: could not read deployment #%d (%s). Reading it again; nothing else is rented until it is known.\n", id, trimSentence(err.Error()))
			}
		} else {
			dep := withID(res.Deployment, id)
			if isActiveStatus(dep.Status) {
				announce()
				return tryResult{kind: tryRented, dep: dep}
			}
			if isClosedStatus(dep.Status) {
				return classifyEnded(dep)
			}
		}

		if opts.now().Sub(created) >= slowCreate {
			announce()
		}
		if opts.now().After(deadline) {
			return tryResult{kind: tryStop, err: fmt.Errorf("deployment #%d is not up after %s and its outcome is not known, so nothing else was tried. A box may exist: check `aq status %d`", id, opts.timeout, id)}
		}
		select {
		case <-opts.after(opts.pollInterval):
		case <-opts.interrupt:
			return interruptedPlacing(opts, id, m)
		}
	}
}

// endedError is the error for a deployment that ended before it ran. A coded
// refusal explains itself, so its sentence is worth more than the bare status.
func endedError(id int, dep api.Deployment) error {
	if dep.FailCode != "" && strings.TrimSpace(dep.FailReason) != "" {
		return fmt.Errorf("deployment %d ended with status %q before coming up: %s", id, dep.Status, strings.TrimSpace(dep.FailReason))
	}
	return fmt.Errorf("deployment %d ended with status %q before coming up", id, dep.Status)
}

// classifyEnded reads a deployment that ended before it ran. Only FAILED with a
// code this knows is proof that nothing was rented.
func classifyEnded(dep api.Deployment) tryResult {
	reason := strings.TrimSpace(dep.FailReason)
	if dep.Status == "FAILED" {
		known := reason
		if known == "" {
			known = "the provider refused with " + dep.FailCode
		}
		switch {
		case dep.FailCode == failNoSpotCapacity || dep.FailCode == failNoCapacity:
			return tryResult{kind: tryRefused, reason: dep.FailCode, err: errors.New(known)}
		case marketStopCodes[dep.FailCode]:
			return tryResult{kind: tryMarketStop, reason: dep.FailCode, err: errors.New(known)}
		}
	}
	if reason == "" {
		reason = "no reason given"
	}
	code := ""
	if dep.FailCode != "" {
		code = ", code " + dep.FailCode
	}
	return tryResult{kind: tryStop, err: fmt.Errorf("deployment #%d ended %s (%s%s) and it is not known whether a machine was rented, so nothing else was tried. Check `aq status %d` and your provider account before running this again", dep.ID, dep.Status, trimSentence(reason), code, dep.ID)}
}

// printMarketLine is the last line of a successful run: which market, and what
// it costs. The server's own word for the market wins over what was asked for.
func printMarketLine(opts upOptions, dep api.Deployment, name string) {
	if dep.Spot != nil {
		name = "on-demand"
		if *dep.Spot {
			name = "Spot"
		}
	}
	price := hourlyPrice(dep)
	if price == "-" {
		price = "a price the server has not reported"
	} else {
		price += "/hr"
	}
	fmt.Fprintf(opts.out, "\nRented %s at %s.\n", name, price)
}

// hourlyPrice is what the box costs an hour. On the customer's own account the
// billed rate is zero to us and the provider's list price is the real number.
func hourlyPrice(dep api.Deployment) string {
	if dep.ProviderListPricePerHour > 0 {
		return fmt.Sprintf("%.4f USD", float64(dep.ProviderListPricePerHour))
	}
	return formatRate(float64(dep.PricePerSecond), dep.Currency)
}
