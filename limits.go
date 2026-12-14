package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/Aquanodeio/aq/internal/api"
)

// limits dispatches `aq limits [ls|set]`: the team spend limits the console
// manages, for an agent or script that has no browser. Caps are whole US cents
// on the wire, so the flags take cents too (no dollar rounding to get wrong).
func limits(args []string) error {
	if len(args) == 0 {
		return limitsList(nil)
	}
	switch args[0] {
	case "ls", "list":
		return limitsList(args[1:])
	case "set":
		return limitsSet(args[1:])
	default:
		return fmt.Errorf("aq limits: unknown subcommand %q, expected ls or set", args[0])
	}
}

func limitsList(args []string) error {
	fs := flag.NewFlagSet("limits ls", flag.ContinueOnError)
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	cred, err := requireLogin()
	if err != nil {
		return err
	}
	return runLimitsList(newControlClient(cred), os.Stdout)
}

func runLimitsList(client *api.Client, out io.Writer) error {
	list, err := client.SpendLimits()
	if err != nil {
		return fmt.Errorf("could not list spend limits: %w", err)
	}
	if len(list) == 0 {
		fmt.Fprintln(out, "No spend limits set. Run `aq limits set --member <id> --monthly-cents <n>` to add one.")
		return nil
	}
	fmt.Fprintf(out, "%-8s  %-36s  %-24s  %-14s  %s\n", "TYPE", "SUBJECT ID", "NAME", "MONTHLY", "PER RUN")
	for _, l := range list {
		label := "-"
		if l.SubjectLabel != nil && *l.SubjectLabel != "" {
			label = *l.SubjectLabel
		}
		fmt.Fprintf(out, "%-8s  %-36s  %-24s  %-14s  %s\n", l.SubjectType, l.SubjectID, label, capText(l.MonthlyCapCents), capText(l.PerRunCapCents))
	}
	return nil
}

func capText(c *int64) string {
	if c == nil {
		return "none"
	}
	return fmt.Sprintf("$%d.%02d", *c/100, *c%100)
}

// parseCapFlag reads one cap flag: a whole number of cents, or "none" to
// remove that cap. Unset (the flag was not passed) is handled by the caller.
func parseCapFlag(name, v string) (*int64, error) {
	v = strings.TrimSpace(v)
	if strings.EqualFold(v, "none") {
		return nil, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 1 {
		return nil, fmt.Errorf("--%s must be a whole number of cents (1 or more) or \"none\", got %q", name, v)
	}
	return &n, nil
}

func limitsSet(args []string) error {
	fs := flag.NewFlagSet("limits set", flag.ContinueOnError)
	member := fs.String("member", "", "the member user id to cap")
	key := fs.String("key", "", "the API key id to cap")
	monthly := fs.String("monthly-cents", "", `monthly cap in US cents, or "none" to remove it`)
	perRun := fs.String("per-run-cents", "", `per-run cap in US cents, or "none" to remove it`)
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	req, err := buildSetLimit(*member, *key, flagPassed(fs, "monthly-cents"), *monthly, flagPassed(fs, "per-run-cents"), *perRun)
	if err != nil {
		return err
	}
	cred, err := requireLogin()
	if err != nil {
		return err
	}
	return runLimitsSet(newControlClient(cred), req, os.Stdout)
}

func buildSetLimit(member, key string, monthlyPassed bool, monthly string, perRunPassed bool, perRun string) (api.SetSpendLimitRequest, error) {
	var req api.SetSpendLimitRequest
	switch {
	case member != "" && key != "":
		return req, errors.New("give --member or --key, not both")
	case member != "":
		req.SubjectType, req.SubjectID = "member", member
	case key != "":
		req.SubjectType, req.SubjectID = "apiKey", key
	default:
		return req, errors.New("usage: aq limits set (--member <id> | --key <id>) [--monthly-cents <n|none>] [--per-run-cents <n|none>]")
	}
	if !monthlyPassed && !perRunPassed {
		return req, errors.New("give --monthly-cents, --per-run-cents, or both")
	}
	var err error
	if monthlyPassed {
		req.SetMonthly = true
		if req.MonthlyCapCents, err = parseCapFlag("monthly-cents", monthly); err != nil {
			return req, err
		}
	}
	if perRunPassed {
		req.SetPerRun = true
		if req.PerRunCapCents, err = parseCapFlag("per-run-cents", perRun); err != nil {
			return req, err
		}
	}
	return req, nil
}

func runLimitsSet(client *api.Client, req api.SetSpendLimitRequest, out io.Writer) error {
	row, err := client.SetSpendLimit(req)
	if err != nil {
		return fmt.Errorf("could not set the spend limit: %w", err)
	}
	fmt.Fprintf(out, "✓ %s %s: monthly %s, per run %s\n", row.SubjectType, row.SubjectID, capText(row.MonthlyCapCents), capText(row.PerRunCapCents))
	return nil
}
