package main

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Aquanodeio/aq/internal/api"
)

// With no region named, the server answers every Spot create with the same
// cheapest offer, so a wait would ask one sold-out region forever. aq therefore
// names the region itself and goes around: each matching region once, best odds
// first, then again from a fresh read of the feed.

// spotRegion is one region a Spot machine can be asked for in.
type spotRegion struct {
	code  string
	gpu   string
	price float64 // the cheapest matching offer there, the one the server picks
	level int
}

// spotRotation remembers where this wait has already asked.
type spotRotation struct {
	tried map[string]bool // refused in this round
	quota map[string]bool // refused by quota: out for the whole wait
	said  string          // what the provider said about the last of those
}

func newSpotRotation() *spotRotation {
	return &spotRotation{tried: map[string]bool{}, quota: map[string]bool{}}
}

// spotOdds orders the provider's own stock signal, best first.
func spotOdds(o api.MarketplaceOffer) int {
	if o.Available > 0 {
		return 0
	}
	if o.AvailabilityLevel != nil {
		switch strings.ToUpper(strings.TrimSpace(*o.AvailabilityLevel)) {
		case "HIGH":
			return 0
		case "MEDIUM":
			return 1
		case "LOW":
			return 2
		}
	}
	return 3
}

func soldOutOffer(o api.MarketplaceOffer) bool {
	return o.Available <= 0 && o.AvailabilityLevel != nil && strings.EqualFold(strings.TrimSpace(*o.AvailabilityLevel), "NONE")
}

func blockedByQuota(o api.MarketplaceOffer) bool {
	return o.AvailabilityReason != nil && *o.AvailabilityReason == "own_quota_reached"
}

// spotRegions lists the regions with a matching Spot offer, best odds first and
// cheapest first within the same odds. blocked says some matched only by offers
// the account's quota does not cover.
func spotRegions(offers []api.MarketplaceOffer, f offerSelectFilter) (regions []spotRegion, blocked bool) {
	at := map[string]int{}
	for _, o := range offersOfKind(matchingOffers(offers, f), true) {
		code := regionCode(o)
		if code == "" || soldOutOffer(o) {
			continue
		}
		if blockedByQuota(o) {
			blocked = true
			continue
		}
		key := strings.ToLower(code)
		i, seen := at[key]
		if !seen {
			// matchingOffers is sorted by price, so the first is the cheapest.
			at[key] = len(regions)
			regions = append(regions, spotRegion{code: code, gpu: o.GPUShortName, price: totalHourlyRate(o), level: spotOdds(o)})
			continue
		}
		regions[i].level = min(regions[i].level, spotOdds(o))
	}
	sort.SliceStable(regions, func(i, j int) bool {
		if regions[i].level != regions[j].level {
			return regions[i].level < regions[j].level
		}
		return regions[i].price < regions[j].price
	})
	return regions, blocked
}

// next picks the region to ask, or nil when every matching one is out by quota.
// When each has been refused once, the round starts over.
func (r *spotRotation) next(regions []spotRegion) *spotRegion {
	var first *spotRegion
	for i := range regions {
		key := strings.ToLower(regions[i].code)
		if r.quota[key] {
			continue
		}
		if !r.tried[key] {
			return &regions[i]
		}
		if first == nil {
			first = &regions[i]
		}
	}
	if first != nil {
		r.tried = map[string]bool{}
	}
	return first
}

// pick reads the team's feed and names the region of the next Spot try. A nil
// region comes with the result that try has instead: a create without a region is
// never sent, because the server would choose the same one again.
func (r *spotRotation) pick(client *api.Client, opts upOptions, attempt int) (*spotRegion, tryResult) {
	feed, err, interrupted := await(opts.interrupt, client.TeamMarketplace)
	if interrupted {
		fmt.Fprintf(opts.errOut, "Stopped during attempt %d. Nothing was rented.\n", attempt)
		return nil, tryResult{kind: tryStop, err: &exitError{code: 130, err: errors.New("interrupted while waiting for supply")}}
	}
	if err != nil {
		return nil, tryResult{kind: tryCouldNot, noRow: true, err: fmt.Errorf("could not read which regions have Spot machines: %w", err)}
	}
	if _, f, ok := unavailableFeed(feed, opts.provider); ok {
		return nil, tryResult{kind: tryCouldNot, noRow: true, reason: f.Reason, err: errors.New(f.Message)}
	}
	regions, blocked := spotRegions(feed.Offers, offerSelectFilter{
		gpuModel: opts.gpuModel, gpuCount: opts.gpuCount, maxPrice: opts.maxPrice, provider: opts.provider,
	})
	if region := r.next(regions); region != nil {
		return region, tryResult{}
	}
	// Regions that did not answer may still have one, so quota is the whole
	// story only when every region was read.
	if (len(regions) > 0 || blocked) && !partlyRead(feed, opts.provider) {
		msg := "your account's quota blocks Spot in every region that has a match"
		if r.said != "" {
			msg += ". " + r.said
		}
		return nil, tryResult{kind: tryMarketStop, noRow: true, reason: "quota", err: errors.New(msg)}
	}
	return nil, tryResult{kind: tryRefused, noRow: true, err: errors.New("no Spot machine matches in any region of your account")}
}

func partlyRead(feed *api.TeamFeed, only string) bool {
	for _, p := range feed.Providers(only) {
		if feed.AccountFeeds[p].Notice != "" {
			return true
		}
	}
	return false
}

// refused records what a region's try ended with. It reports whether a quota
// put that region out, which ends the region and not the market.
func (r *spotRotation) refused(code string, res tryResult) bool {
	key := strings.ToLower(code)
	switch {
	case res.kind == tryMarketStop && res.reason == "quota":
		r.quota[key], r.said = true, res.err.Error()
		return true
	case res.kind == tryRefused:
		r.tried[key] = true
	}
	return false
}
