package main

import (
	"strings"
	"testing"
	"time"
)

func sameFeed(rows ...string) func(int) (string, int) {
	return func(int) (string, int) { return feedBody(accountFeed, rows...), 0 }
}

// regionsAsked is the region of each Spot create, in order.
func (s *marketServer) regionsAsked(t *testing.T) string {
	t.Helper()
	var out []string
	for _, c := range s.creates {
		region, present := c.body["region"].(string)
		if !c.spot {
			if present {
				t.Errorf("a Spot region followed the request to on-demand: %v", c.body)
			}
			continue
		}
		if !present {
			region = "NONE"
		}
		out = append(out, region)
	}
	return strings.Join(out, " ")
}

func TestSpotReachesTheSecondRegionWhenTheFirstRefuses(t *testing.T) {
	s := &marketServer{
		spot:     []step{noSpot, boxUp},
		onDemand: []step{noDemand},
		feed:     sameFeed(spotIn("us-east-2", "HIGH", 0.30), spotIn("eu-north-1", "HIGH", 0.41)),
	}
	out, err := runMarkets(t, s, nil)
	if got := s.regionsAsked(t); err != nil || got != "us-east-2 eu-north-1" {
		t.Fatalf("err=%v regions=%q\n%s", err, got, out)
	}
	if !strings.Contains(out, "Trying Spot L4 in eu-north-1 ($0.41/hr)...") {
		t.Errorf("the region must be printed:\n%s", out)
	}
}

func TestSpotRotatesByOddsThenPriceThenStartsOver(t *testing.T) {
	s := &marketServer{
		spot: []step{noSpot, noSpot, noSpot, noSpot, noSpot, boxUp},
		feed: sameFeed(
			spotIn("cheap-unknown", "UNKNOWN", 0.10),
			spotIn("dear-high", "HIGH", 0.50),
			spotIn("cheap-high", "HIGH", 0.40),
			spotIn("gone", "NONE", 0.05),
		),
	}
	_, err := runMarkets(t, s, spotOnly)
	want := "cheap-high dear-high cheap-unknown cheap-high dear-high cheap-unknown"
	if got := s.regionsAsked(t); err != nil || got != want {
		t.Errorf("err=%v\n got %q\nwant %q", err, got, want)
	}
	if s.feeds != 6 {
		t.Errorf("each try reads the feed fresh: %d reads", s.feeds)
	}
}

func TestSpotUsesWhatTheFeedSaysNow(t *testing.T) {
	s := &marketServer{spot: []step{noSpot, boxUp}, feed: func(n int) (string, int) {
		if n == 1 {
			return feedBody(accountFeed, spotIn("a", "HIGH", 0.3)), 0
		}
		return feedBody(accountFeed, spotIn("a", "HIGH", 0.3), spotIn("b", "LOW", 0.9)), 0
	}}
	if _, err := runMarkets(t, s, spotOnly); err != nil || s.regionsAsked(t) != "a b" {
		t.Errorf("err=%v regions=%q", err, s.regionsAsked(t))
	}
}

func TestAQuotaRegionIsNeverAskedAgain(t *testing.T) {
	for name, quota := range map[string]step{"failed row": failedWith("quota"), "409": accountRefused("quota")} {
		t.Run(name, func(t *testing.T) {
			s := &marketServer{
				spot: []step{quota, noSpot, noSpot, noSpot, noSpot, boxUp},
				feed: sameFeed(spotIn("full", "HIGH", 0.3), spotIn("b", "HIGH", 0.4), spotIn("c", "HIGH", 0.5)),
			}
			out, err := runMarkets(t, s, spotOnly)
			if got := s.regionsAsked(t); err != nil || got != "full b c b c b" {
				t.Errorf("err=%v regions=%q", err, got)
			}
			if strings.Count(out, "Leaving full out from now on") != 1 {
				t.Errorf("want one line about the region:\n%s", out)
			}
		})
	}
}

func TestSpotEndsWhenQuotaBlocksEveryRegion(t *testing.T) {
	two := sameFeed(spotIn("a", "HIGH", 0.3), spotIn("b", "HIGH", 0.4))
	s := &marketServer{spot: []step{failedWith("quota")}, feed: two}
	if _, err := runMarkets(t, s, spotOnly); err == nil || !strings.Contains(err.Error(), "quota blocks Spot in every region") || s.regionsAsked(t) != "a b" {
		t.Errorf("err=%v regions=%q", err, s.regionsAsked(t))
	}

	// The feed already says so: nothing is asked, and on-demand carries on.
	blocked := strings.Replace(spotIn("a", "UNKNOWN", 0.3), `"price"`, `"availabilityReason":"own_quota_reached","price"`, 1)
	s = &marketServer{onDemand: []step{noDemand, boxUp}, feed: sameFeed(blocked)}
	if out, err := runMarkets(t, s, nil); err != nil || len(s.creates) != 2 || s.regionsAsked(t) != "" {
		t.Errorf("err=%v creates=%+v\n%s", err, s.creates, out)
	}

	// Some regions did not answer, so quota is not known to be the whole story.
	s = &marketServer{spot: []step{boxUp}, feed: func(n int) (string, int) {
		if n < 3 {
			return feedBody(partialFeed, blocked), 0
		}
		return feedBody(accountFeed, blocked, spotIn("b", "HIGH", 0.4)), 0
	}}
	if _, err := runMarkets(t, s, spotOnly); err != nil || s.regionsAsked(t) != "b" {
		t.Errorf("err=%v regions=%q", err, s.regionsAsked(t))
	}
}

func TestPermissionMissingInOneRegionStillEndsTheMarket(t *testing.T) {
	s := &marketServer{spot: []step{failedWith("permission_missing")}, feed: sameFeed(spotIn("a", "HIGH", 0.3), spotIn("b", "HIGH", 0.4))}
	if _, err := runMarkets(t, s, spotOnly); err == nil || len(s.creates) != 1 {
		t.Errorf("err=%v creates=%d", err, len(s.creates))
	}
}

func TestUnreadableFeedMeansNoSpotTry(t *testing.T) {
	for name, bad := range map[string]func() (string, int){
		"feed down":      func() (string, int) { return "", 500 },
		"account unread": func() (string, int) { return feedBody(readingFeed, runpodRow), 0 },
	} {
		t.Run(name, func(t *testing.T) {
			s := &marketServer{spot: []step{boxUp}, feed: func(n int) (string, int) {
				if n <= 3 {
					return bad()
				}
				return feedBody(accountFeed, spotIn("a", "HIGH", 0.3)), 0
			}}
			out, err := runMarkets(t, s, spotOnly)
			if err != nil || s.regionsAsked(t) != "a" || !strings.Contains(out, "could not look at supply") {
				t.Errorf("err=%v regions=%q\n%s", err, s.regionsAsked(t), out)
			}
			// Nothing was created, so there is no failed row to space out.
			if len(s.creates) == 1 && s.creates[0].at > 3*defaultRetryGap {
				t.Errorf("looked again only after %s", s.creates[0].at)
			}

			s = &marketServer{feed: func(int) (string, int) { return bad() }}
			_, err = runMarkets(t, s, func(o *upOptions) { spotOnly(o); o.retryFor = 5 * time.Minute })
			if err == nil || strings.Contains(err.Error(), noOfferMatches) || len(s.creates) != 0 {
				t.Errorf("an unread feed is not 'no offer': %v", err)
			}
		})
	}
}

func TestTheUsersRegionIsNotRotated(t *testing.T) {
	s := &marketServer{spot: []step{noSpot, noSpot, boxUp}, feed: sameFeed(spotIn("other", "HIGH", 0.1))}
	_, err := runMarkets(t, s, func(o *upOptions) { spotOnly(o); o.region = "eu-west-1" })
	if err != nil || s.regionsAsked(t) != "eu-west-1 eu-west-1 eu-west-1" || s.feeds != 0 {
		t.Errorf("err=%v regions=%q feeds=%d", err, s.regionsAsked(t), s.feeds)
	}
}

func TestSpotRegionsRespectTheFilters(t *testing.T) {
	s := &marketServer{spot: []step{boxUp}, feed: sameFeed(
		spotIn("too-dear", "HIGH", 9),
		strings.Replace(spotIn("wrong-gpu", "HIGH", 0.1), `"L4"`, `"T4"`, 1),
		strings.Replace(spotIn("shared", "HIGH", 0.1), `"price"`, `"browseOnly":true,"price"`, 1),
		strings.Replace(spotIn("not-spot", "HIGH", 0.1), `"spot"`, `"instant"`, 1),
		spotIn("right", "LOW", 0.5),
	)}
	_, err := runMarkets(t, s, func(o *upOptions) { spotOnly(o); o.gpuModel, o.maxPrice, o.provider = "l4", 1, "aws" })
	if err != nil || s.regionsAsked(t) != "right" {
		t.Errorf("err=%v regions=%q", err, s.regionsAsked(t))
	}
}
