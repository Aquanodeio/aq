package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/Aquanodeio/aq/internal/api"
)

// accountFeedUnavailableCode is the server's code for "your own provider
// account is connected and could not be read". Nothing was created, and it says
// nothing about supply.
const accountFeedUnavailableCode = "account_feed_unavailable"

// accountFeedReason returns the reason and provider of that refusal; ok is
// false for every other error.
func accountFeedReason(err error) (provider, reason string, ok bool) {
	var apiErr *api.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable || len(apiErr.Data) == 0 {
		return "", "", false
	}
	var body struct {
		Code     string `json:"code"`
		Provider string `json:"provider"`
		Reason   string `json:"reason"`
	}
	if json.Unmarshal(apiErr.Data, &body) != nil || body.Code != accountFeedUnavailableCode {
		return "", "", false
	}
	return body.Provider, body.Reason, true
}

// asAccountFeedUnavailable gives that refusal its own exit code and says what
// it does not mean. Like asConnectorOffline it runs once, in run, so every verb
// that can create a box is covered.
func asAccountFeedUnavailable(err error) error {
	var done *exitError
	if errors.As(err, &done) {
		return err
	}
	provider, reason, ok := accountFeedReason(err)
	if !ok {
		return err
	}
	return &exitError{code: exitAccountFeedUnavailable, err: fmt.Errorf("%w\n    %s", err, couldNotLookNote(provider, reason))}
}

func couldNotLookNote(provider, reason string) string {
	return fmt.Sprintf("Aquanode could not read your %s account (reason: %s). That says nothing about capacity, and nothing was rented", provider, orDash(reason))
}

// accountFeedError is the same answer when aq met it reading the feed itself
// rather than from a refused create.
func accountFeedError(provider string, f api.AccountFeed) error {
	return &exitError{code: exitAccountFeedUnavailable, err: fmt.Errorf("%s\n    %s", f.Message, couldNotLookNote(provider, f.Reason))}
}

// unavailableFeed returns the first account feed that could not be read among
// those the caller asked about.
func unavailableFeed(feed *api.TeamFeed, only string) (string, api.AccountFeed, bool) {
	for _, p := range feed.Providers(only) {
		if f := feed.AccountFeeds[p]; f.State == api.AccountFeedUnavailable {
			return p, f, true
		}
	}
	return "", api.AccountFeed{}, false
}

// printAccountFeedNotes says, on stderr, whatever the rows alone cannot.
func printAccountFeedNotes(errOut io.Writer, feed *api.TeamFeed, only string) {
	for _, p := range feed.Providers(only) {
		f := feed.AccountFeeds[p]
		switch f.State {
		case api.AccountFeedRead:
			if f.Notice != "" {
				fmt.Fprintf(errOut, "%s: %s\n", p, f.Notice)
			}
		case api.AccountFeedUnavailable:
			fmt.Fprintf(errOut, "%s: %s (reason: %s). No %s machines are listed.\n", p, trimSentence(f.Message), orDash(f.Reason), p)
		case api.AccountFeedNotConnected:
			fmt.Fprintf(errOut, "%s: not connected. Its rows are for browsing only, not your account's regions or quotas. Add a key with `aq accounts add %s`.\n", p, p)
		}
	}
}
