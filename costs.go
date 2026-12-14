package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"text/tabwriter"

	"github.com/Aquanodeio/aq/internal/api"
)

var costDateRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// costs prints `aq costs [--from D] [--to D] [--json]`: the team's ESTIMATED
// list-price spend for a UTC period (default: this calendar month), sliced by
// provider, member and API key. It is an estimate of GPU time on your own
// provider accounts, not a bill, and needs a full-scope credential.
func costs(args []string) error {
	fs := flag.NewFlagSet("costs", flag.ContinueOnError)
	from := fs.String("from", "", "first day, YYYY-MM-DD (UTC; default: first of this month)")
	to := fs.String("to", "", "last day, YYYY-MM-DD (UTC, inclusive; default: today)")
	asJSON := fs.Bool("json", false, "print the response as JSON")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	for name, v := range map[string]string{"from": *from, "to": *to} {
		if v != "" && !costDateRE.MatchString(v) {
			return fmt.Errorf("--%s must be a YYYY-MM-DD date, got %q", name, v)
		}
	}
	cred, err := requireLogin()
	if err != nil {
		return err
	}
	return runCosts(newControlClient(cred), *from, *to, *asJSON, os.Stdout)
}

func runCosts(client *api.Client, from, to string, asJSON bool, out io.Writer) error {
	c, err := client.Costs(from, to)
	if err != nil {
		return fmt.Errorf("could not read costs: %w", err)
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(c)
	}
	fmt.Fprintf(out, "Estimated spend %s to %s: %s over %.1f GPU-hours (list-price estimate, not a bill)\n",
		c.Period.From, c.Period.To, centsText(c.Totals.CostCents), c.Totals.GPUSeconds/3600)
	printSlices(out, "By provider", c.ByProvider)
	printSlices(out, "By member", c.ByMember)
	printSlices(out, "By API key", c.ByAPIKey)
	return nil
}

func centsText(c float64) string { return fmt.Sprintf("$%.2f", c/100) }

func printSlices(out io.Writer, title string, slices []api.CostSlice) {
	if len(slices) == 0 {
		return
	}
	fmt.Fprintf(out, "\n%s\n", title)
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for _, s := range slices {
		name := "(unattributed)"
		switch {
		case s.Label != nil && *s.Label != "":
			name = *s.Label
		case s.Key != nil && *s.Key != "":
			name = *s.Key
		}
		fmt.Fprintf(tw, "  %s\t%s\t%.1f GPU-h\n", name, centsText(s.CostCents), s.GPUSeconds/3600)
	}
	tw.Flush()
}
