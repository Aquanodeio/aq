package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Aquanodeio/aq/internal/api"
)

const creditsUsage = "usage: aq credits [buy <pack> [--wait|--no-wait] [--timeout 15m]]"

const creditsPollInterval = 5 * time.Second

// credits shows the balance, or `buy`s a pack: it prints a payment link the person opens. The CLI
// never sees a card, and creating the link charges nothing.
func credits(args []string) error {
	if len(args) > 0 && args[0] == "buy" {
		return creditsBuy(args[1:])
	}
	fs := flag.NewFlagSet("credits", flag.ContinueOnError)
	rest, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return errors.New(creditsUsage)
	}
	cred, err := requireLogin()
	if err != nil {
		return err
	}
	return runCredits(newControlClient(cred), os.Stdout)
}

func runCredits(client *api.Client, out io.Writer) error {
	c, err := client.Credits()
	if err != nil {
		return fmt.Errorf("could not read the balance: %w", err)
	}
	if c.Credits == nil {
		return errors.New("the server sent no balance")
	}
	fmt.Fprintf(out, "Balance: %s\n", formatCredits(*c.Credits))
	switch c.Line {
	case lineRun:
		fmt.Fprintln(out, "This team is on Aquanode Run: your connected cloud accounts bill you for GPU time.")
	case lineCreate:
		fmt.Fprintln(out, "Add more with `aq credits buy <pack>`.")
	}
	return nil
}

func formatCredits(n float64) string {
	return fmt.Sprintf("%.0f credits ($%.2f)", n, n/api.CreditsPerDollar)
}

type creditsBuyOptions struct {
	packID      string
	wait        bool
	timeout     time.Duration
	openBrowser func(string) error // nil: do not open one
	now         func() time.Time
	sleep       func(time.Duration)
}

func creditsBuy(args []string) error {
	fs := flag.NewFlagSet("credits buy", flag.ContinueOnError)
	wait := fs.Bool("wait", false, "wait for the payment to arrive (the default on a terminal)")
	noWait := fs.Bool("no-wait", false, "print the payment link and exit (the default in a script or agent)")
	timeout := fs.Duration("timeout", 15*time.Minute, "how long to wait for the payment")
	rest, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 1 || (*wait && *noWait) {
		return errors.New(creditsUsage)
	}
	cred, err := requireLogin()
	if err != nil {
		return err
	}
	person := hasHumanOversight(os.Getenv, isInteractiveStdin())
	opts := creditsBuyOptions{
		wait: *wait || (person && !*noWait), timeout: *timeout, now: time.Now, sleep: time.Sleep,
	}
	if len(rest) == 1 {
		opts.packID = strings.TrimPrefix(rest[0], "$")
	}
	if person && os.Getenv("AQ_NO_BROWSER") == "" {
		opts.openBrowser = openBrowser
	}
	return runCreditsBuy(newControlClient(cred), opts, os.Stdout)
}

func runCreditsBuy(client *api.Client, o creditsBuyOptions, out io.Writer) error {
	before, err := client.Credits()
	if err != nil {
		return fmt.Errorf("could not read the balance: %w", err)
	}
	if before.Line == lineRun {
		return errors.New("this team is on Aquanode Run, where your own cloud accounts bill you and there are no credits to buy; connect one with `aq keys add <provider>`")
	}
	packs, err := client.CreditPacks()
	if err != nil {
		return fmt.Errorf("could not list the credit packs: %w", err)
	}
	var pack *api.CreditPack
	names := make([]string, 0, len(packs))
	for i := range packs {
		names = append(names, fmt.Sprintf("%s ($%.0f)", packs[i].ID, packs[i].PriceUSD))
		if packs[i].ID == o.packID {
			pack = &packs[i]
		}
	}
	if pack == nil {
		if len(names) == 0 {
			return errors.New("no credit packs are on sale right now")
		}
		return fmt.Errorf("pick a pack: aq credits buy <pack>, one of %s", strings.Join(names, ", "))
	}
	link, err := client.PackCheckout(pack.ID)
	if err != nil {
		return fmt.Errorf("could not create the payment link: %w", err)
	}
	fmt.Fprintf(out, "Pay $%.2f for %.0f credits here:\n\n    %s\n\n", pack.PriceUSD, pack.Credits, link)
	if o.openBrowser != nil {
		_ = o.openBrowser(link)
	}
	if !o.wait {
		fmt.Fprintln(out, "The credits arrive after payment. Check with `aq credits`.")
		return nil
	}
	if before.Credits == nil {
		return errors.New("the server sent no starting balance, so the payment cannot be watched; check with `aq credits`")
	}

	fmt.Fprintln(out, "Waiting for the payment (Ctrl-C stops waiting, the link keeps working)...")
	deadline := o.now().Add(o.timeout)
	last := *before.Credits
	for o.now().Before(deadline) {
		o.sleep(creditsPollInterval)
		c, err := client.Credits()
		if err != nil {
			var apiErr *api.APIError
			if errors.As(err, &apiErr) && (apiErr.Status == 401 || apiErr.Status == 403) {
				return err
			}
			continue // a blip: the payment does not depend on this poll
		}
		if c.Credits == nil {
			continue
		}
		// A running machine draws the balance down meanwhile, so compare with the previous reading,
		// and with half the pack so nothing smaller is mistaken for it.
		if *c.Credits-last >= pack.Credits/2 {
			fmt.Fprintf(out, "✓ Payment received. Balance: %s\n", formatCredits(*c.Credits))
			return nil
		}
		last = *c.Credits
	}
	return &exitError{
		code: exitWatchTimeout,
		err:  fmt.Errorf("no payment seen after %s; the link keeps working, check later with `aq credits`", o.timeout),
	}
}
