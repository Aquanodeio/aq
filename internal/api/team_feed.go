package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// The team's own feed. On Aquanode Run a team rents on its own provider
// accounts, and for some providers what is on sale depends on the account: its
// regions, its quotas, its prices. Only the authenticated route can show that;
// GET /marketplace is one shared feed for everybody.

// The states an account feed can be in.
const (
	AccountFeedRead         = "account"       // the rows are this account's own
	AccountFeedUnavailable  = "unavailable"   // connected, and could not be read
	AccountFeedNotConnected = "not_connected" // no key: the rows are for browsing
)

// AccountFeedReading is the one `unavailable` reason that ends on its own: the
// first read of the account is still running.
const AccountFeedReading = "reading"

// AccountFeed says how one provider's rows in the team feed came to be.
type AccountFeed struct {
	State string `json:"state"`
	// Notice is set on a read that only some regions answered.
	Notice string `json:"notice"`
	// Reason and Message are set when State is "unavailable". Message is the
	// server's sentence, shown as sent.
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// TeamFeed is GET /marketplace/cached. AccountFeeds is keyed by provider and
// nil on a feed that is not built from the team's own accounts: nil says
// nothing about what is connected.
type TeamFeed struct {
	Offers       []MarketplaceOffer
	AccountFeeds map[string]AccountFeed
}

// TeamMarketplace fetches the feed of the team this client is logged in as.
func (c *Client) TeamMarketplace() (*TeamFeed, error) {
	req, err := http.NewRequest(http.MethodGet, c.BaseURL+"/marketplace/cached", nil)
	if err != nil {
		return nil, err
	}
	feed := &TeamFeed{}
	raw, err := c.doRaw(req, &feed.Offers)
	if err != nil {
		return nil, err
	}
	// accountFeeds is a sibling of `data`, so the envelope decode drops it.
	var side struct {
		AccountFeeds map[string]AccountFeed `json:"accountFeeds"`
	}
	if err := json.Unmarshal(raw, &side); err != nil {
		return nil, fmt.Errorf("parse account feeds: %w", err)
	}
	feed.AccountFeeds = side.AccountFeeds
	for i := range feed.Offers {
		feed.Offers[i].trimStrings()
	}
	return feed, nil
}

// Providers lists the account feeds in a stable order, narrowed to one provider
// when `only` is set.
func (f *TeamFeed) Providers(only string) []string {
	only = strings.ToLower(strings.TrimSpace(only))
	var out []string
	for p := range f.AccountFeeds {
		if only == "" || strings.ToLower(p) == only {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}
