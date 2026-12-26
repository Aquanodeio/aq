package main

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/Aquanodeio/aq/internal/api"
)

// boxDefaultCPU/Memory/StorageGB are the last-resort resource sizes used only
// when a marketplace offer's own reported number is unusable (zero, absent,
// or an unrecognized unit), mirroring the console's own `BOX` fallback
// (`app/pods/new/page.tsx`: `{cpu: 4, memory: 32, storage: 100}`), since
// `resource.cpu`/`.memory`/`.storage` are required, non-nullable fields on
// the wire and omitting one is not an option.
const (
	boxDefaultCPU       = 4
	boxDefaultMemoryGB  = 32
	boxDefaultStorageGB = 100
)

// communityTier is the feed's cloud_type for a machine in someone's own rig
// rather than a data center.
const communityTier = "community"

// offerSelectFilter narrows the marketplace search `aq start`/`aq move` run
// client-side before building a full OfferSelection: this model's
// /setups/:id/{start,move} takes one ALREADY-CHOSEN offer, not a filter the
// orchestrator resolves server-side the way `aq up`/`aq deploy` do.
type offerSelectFilter struct {
	gpuModel string
	gpuCount int
	maxPrice float64
	provider string
	spot     bool // only Spot machines; unset, buildOfferSelection skips them
}

// gpuIdentity is the case-, space- and hyphen-insensitive identity every
// client-side GPU name comparison uses, so "RTX 4090", "rtx-4090" and the
// feed's own "RTX4090" are one name. The server canonicalizes the same
// way at write; the feed spelling is what gets stored.
func gpuIdentity(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// matchingOffers filters the live marketplace by f and returns the matches
// sorted cheapest-TOTAL-first. Extracted from selectCheapestOffer so
// buildOfferSelection can prefer confirmed supply over the raw cheapest pick
// without a second copy of the filter.
func matchingOffers(offers []api.MarketplaceOffer, f offerSelectFilter) []api.MarketplaceOffer {
	gpu := gpuIdentity(f.gpuModel)
	provider := strings.ToLower(strings.TrimSpace(f.provider))

	var matches []api.MarketplaceOffer
	for _, o := range offers {
		// Shown for its price only: no account is connected to rent it on.
		if o.BrowseOnly {
			continue
		}
		if gpu != "" && !strings.Contains(gpuIdentity(o.GPUShortName), gpu) {
			continue
		}
		if provider != "" && strings.ToLower(o.Provider) != provider {
			continue
		}
		if f.gpuCount > 0 && o.GPUCount < f.gpuCount {
			continue
		}
		if f.maxPrice > 0 && totalHourlyRate(o) > f.maxPrice {
			continue
		}
		matches = append(matches, o)
	}

	sort.SliceStable(matches, func(i, j int) bool {
		return totalHourlyRate(matches[i]) < totalHourlyRate(matches[j])
	})
	return matches
}

// selectCheapestOffer filters the live marketplace by f and returns the
// cheapest matching offer by TOTAL hourly price, matching `aq up`/`aq
// deploy`'s own --max-price convention ("the WHOLE offer's price, not
// per-GPU"), not `aq gpus`'s per-GPU-rate convention, since a caller renting
// here is billed the total. --gpus matches "at least this many", the same
// semantics `aq up`'s own flag documents.
//
// Deliberately NO availability gate here: `aq up --when-available`'s
// pickQueueTemplate reuses this matcher for a SOLD-OUT row on purpose (it
// seeds a queued request's identity fields from an offer that by construction
// has no capacity right now). The rent-now path guards availability in
// buildOfferSelection instead.
func selectCheapestOffer(offers []api.MarketplaceOffer, f offerSelectFilter) (api.MarketplaceOffer, error) {
	matches := matchingOffers(offers, f)
	if len(matches) == 0 {
		return api.MarketplaceOffer{}, fmt.Errorf("no offer matches those filters; try `aq gpus` to see what's available")
	}
	return matches[0], nil
}

// toGB converts a MemorySize into GB, mirroring the console's own `toGB`
// (`lib/utils.ts`) exactly: GB unchanged, TB*1024, MB/1024, any other unit
// UNKNOWN (nil) rather than guessed at: a value we can't convert must never
// silently become 0 or the raw number in the wrong unit.
func toGB(m api.MemorySize) *float64 {
	if !(m.Value > 0) {
		return nil
	}
	var gb float64
	switch m.Unit {
	case "GB":
		gb = m.Value
	case "TB":
		gb = m.Value * 1024
	case "MB":
		gb = m.Value / 1024
	default:
		return nil
	}
	return &gb
}

// offerToResourceSpec builds the `resource` object a Start/Move offer needs
// from a chosen marketplace offer, the same fields the console's
// `transformToBackendFormat` derives from a `chosenOffer`
// (`lib/utils/deployment-config-builder.ts`), field for field:
// desiredInstanceId <- offer.address, location_id <- offer.location_id,
// gpuUnits <- offer.gpuCount, gpuModel <- offer.gpuShortName. CPU/memory/
// storage fall back to the box default only when the offer's own number is
// unusable (see toGB). Sending the offer's real spec is what the console
// itself does for every provider except akash's own flat request, which aq
// has no equivalent per-provider table for and does not attempt to replicate.
func offerToResourceSpec(o api.MarketplaceOffer) api.ResourceSpec {
	cpu := o.AvailableCPU
	if cpu <= 0 {
		cpu = boxDefaultCPU
	}

	memoryGB := boxDefaultMemoryGB
	if gb := toGB(o.AvailableMemory); gb != nil {
		memoryGB = int(*gb)
	}

	storageGB := boxDefaultStorageGB
	if gb := toGB(o.AvailableStorage); gb != nil {
		storageGB = int(*gb)
	}

	return api.ResourceSpec{
		CPU:               cpu,
		Memory:            fmt.Sprintf("%dGi", memoryGB),
		Storage:           fmt.Sprintf("%dGi", storageGB),
		GPUUnits:          o.GPUCount,
		GPUModel:          o.GPUShortName,
		DesiredInstanceID: o.Address,
		Region:            normalizeOfferRegion(o.Region),
		LocationID:        o.LocationID,
		CloudType:         o.CloudType,
	}
}

// regionPlaceholders mirrors the console's own REGION_PLACEHOLDERS
// (`lib/utils/deployment-config-builder.ts`) and the orchestrator's
// REGION_PLACEHOLDERS in deployment.repository.ts: every spelling a
// provider's feed has been observed sending that means "no region", folded
// to an ABSENT key rather than stored as a placeholder string. Kept in sync
// by hand across all three repos, same as the two existing copies already
// are.
var regionPlaceholders = map[string]bool{
	"":          true,
	"n/a":       true,
	"na":        true,
	"none":      true,
	"null":      true,
	"undefined": true,
	"unknown":   true,
}

// normalizeOfferRegion trims and folds a placeholder region to "" so the
// caller's `omitempty` drops the key entirely, matching the console's
// normalizeRegion.
func normalizeOfferRegion(region string) string {
	trimmed := strings.TrimSpace(region)
	if regionPlaceholders[strings.ToLower(trimmed)] {
		return ""
	}
	return trimmed
}

// buildOfferSelection resolves the cheapest CONFIRMED-available offer
// matching f and turns it into the OfferSelection Start/Move need, including
// a real SSH key (minted if the caller has none, the same ensureSSHKey
// up.go/deploy.go already use).
//
// This is the rent-now path, so it gates on positive availability: a
// could-not-look offer (Available 0 + level UNKNOWN, e.g. akash's
// free-capacity figure, which cannot predict a bid)
// is skipped in favour of the cheapest positively-available match, and when
// every match is unconfirmed the rent is REFUSED before anything billable
// happens. The one exception is a provider that never reports stock and that
// the user named. Spot is skipped unless asked for. Picking an unconfirmed offer here is exactly the console bug this
// guards: a cheap row the feed can't vouch for wins the pick and the deploy
// burns its bid-poll ladder (or a create 400) before failing.
func buildOfferSelection(client *api.Client, out io.Writer, f offerSelectFilter) (api.OfferSelection, error) {
	offer, err := pickOffer(client, out, f)
	if err != nil {
		return api.OfferSelection{}, err
	}
	return offerSelectionFor(client, out, offer)
}

// pickOffer is the choice alone, for a caller that has something to say about
// the machine before it acts (`aq move`).
func pickOffer(client *api.Client, out io.Writer, f offerSelectFilter) (api.MarketplaceOffer, error) {
	// The team's own feed: the shared one can list a machine this team's
	// account cannot rent, and misses the ones only it can.
	feed, err := client.TeamMarketplace()
	if err != nil {
		return api.MarketplaceOffer{}, fmt.Errorf("could not fetch the marketplace: %w", err)
	}
	all := matchingOffers(feed.Offers, f)
	matches := offersOfKind(all, f.spot)
	if len(matches) == 0 {
		// An unread account may hold the match, so this is not "no offer".
		if p, af, ok := unavailableFeed(feed, f.provider); ok {
			return api.MarketplaceOffer{}, accountFeedError(p, af)
		}
		if len(all) > 0 && !f.spot {
			return api.MarketplaceOffer{}, errors.New("only Spot machines match those filters, and the provider can take a Spot machine back at any time. Nothing was rented; add --spot to rent one anyway")
		}
		if len(all) > 0 {
			return api.MarketplaceOffer{}, errors.New("no Spot machine matches those filters; leave --spot out to rent any other kind")
		}
		return api.MarketplaceOffer{}, fmt.Errorf("no offer matches those filters; try `aq gpus` to see what's available")
	}
	for _, m := range matches {
		if positivelyAvailable(m) {
			return m, nil
		}
	}
	// Nothing is confirmed. A provider that never reports stock can still be
	// tried, but only when the user named it: the server applies the same rule
	// to `aq up`.
	for _, m := range matches {
		if !neverReportsStock(m) {
			continue
		}
		if strings.TrimSpace(f.provider) == "" {
			return api.MarketplaceOffer{}, fmt.Errorf("no matching offer is confirmed free, so nothing was rented. %s only tells us whether a machine is free when we try to rent it: add --provider %s to try", m.Provider, m.Provider)
		}
		fmt.Fprintf(out, "%s only tells us whether a machine is free when we try to rent it. Trying %s in %s.\n", m.Provider, m.GPUShortName, orDash(regionCode(m)))
		return m, nil
	}
	return api.MarketplaceOffer{}, fmt.Errorf(
		"every matching offer is unconfirmed supply (the feed cannot confirm stock it can rent right now), so nothing was rented; run `aq gpus` to compare confirmed offers")
}

// offersOfKind keeps only Spot machines, or only the others.
func offersOfKind(offers []api.MarketplaceOffer, spot bool) []api.MarketplaceOffer {
	var kept []api.MarketplaceOffer
	for _, o := range offers {
		if spotOffer(o) == spot {
			kept = append(kept, o)
		}
	}
	return kept
}

// neverReportsStock is an offer whose provider publishes no stock at all, so
// only trying to rent it says whether it is free. A blocked quota is also an
// UNKNOWN level, with a different reason, and is not worth trying.
func neverReportsStock(o api.MarketplaceOffer) bool {
	return o.AvailabilityLevel != nil && strings.EqualFold(strings.TrimSpace(*o.AvailabilityLevel), "UNKNOWN") &&
		o.AvailabilityReason != nil && *o.AvailabilityReason == "provider_never_reports"
}

// offerSelectionFor turns an ALREADY-CHOSEN offer into an OfferSelection,
// minting an SSH key if the caller has none. Split out of buildOfferSelection
// so a caller that picks its offer by other rules (`aq up --when-available`
// wants a sold-out row, with no price or availability filter) reuses the one
// builder instead of writing a second.
func offerSelectionFor(client *api.Client, out io.Writer, offer api.MarketplaceOffer) (api.OfferSelection, error) {
	if offer.CloudType == communityTier {
		fmt.Fprintf(out, "Using a community machine: %s at $%.2f/hr. It is cheaper than a data center one, and its owner can take it back.\n", offer.GPUShortName, totalHourlyRate(offer))
	}

	sshKeyID, err := ensureSSHKey(client, out)
	if err != nil {
		return api.OfferSelection{}, err
	}

	return api.OfferSelection{
		Resource: offerToResourceSpec(offer),
		Provider: api.ProviderSpec{Name: strings.ToLower(strings.TrimSpace(offer.Provider))},
		SSHKeyID: sshKeyID,
	}, nil
}
