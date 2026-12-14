package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/Aquanodeio/aq/internal/api"
)

// keys dispatches `aq keys ls|add|rm`: the provider keys the TEAM stores with
// Aquanode (the "hosted" keys the console's browser form writes), as opposed to
// `aq accounts`, which keeps keys on this machine for `aq connect`.
//
// A key value is read from stdin only (a no-echo prompt on a terminal, one line
// per field when piped), never from a flag: argv lands in shell history and the
// process list. Nothing here prints a value; the server returns status only.
func keys(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: aq keys <ls|add|rm> ...")
	}
	switch args[0] {
	case "ls", "list":
		return keysList(args[1:])
	case "add":
		return keysAdd(args[1:])
	case "rm", "remove":
		return keysRemove(args[1:])
	default:
		return fmt.Errorf("aq keys: unknown subcommand %q, expected ls, add or rm", args[0])
	}
}

func keysList(args []string) error {
	fs := flag.NewFlagSet("keys ls", flag.ContinueOnError)
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	cred, err := requireLogin()
	if err != nil {
		return err
	}
	return runKeysList(newControlClient(cred), os.Stdout)
}

func runKeysList(client *api.Client, out io.Writer) error {
	list, err := client.HostedKeys()
	if err != nil {
		return fmt.Errorf("could not list keys: %w", err)
	}
	if len(list) == 0 {
		fmt.Fprintln(out, "No stored provider keys. Run `aq keys add <provider>` to add one.")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "PROVIDER\tFINGERPRINT\tSTATUS\tADDED")
	for _, k := range list {
		status := k.Status
		if k.Detail != "" {
			status += " (" + k.Detail + ")"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", k.Provider, k.Fingerprint, status, k.CreatedAt)
	}
	return tw.Flush()
}

// keysAddDeps are the seams a test replaces.
type keysAddDeps struct {
	providers func() ([]api.ConnectorProvider, error)
	prompt    func(label string, secret bool) (string, error)
	add       func(provider string, fields map[string]string) (*api.HostedKey, error)
	out       io.Writer
}

func keysAdd(args []string) error {
	fs := flag.NewFlagSet("keys add", flag.ContinueOnError)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: aq keys add <provider>   (the key is read from stdin, never from a flag)")
	}
	cred, err := requireLogin()
	if err != nil {
		return err
	}
	client := newControlClient(cred)
	return runKeysAdd(keysAddDeps{
		providers: client.ConnectorProviders,
		prompt:    promptFromTerminal,
		add:       client.AddHostedKey,
		out:       os.Stdout,
	}, positional[0])
}

func runKeysAdd(d keysAddDeps, provider string) error {
	provider = strings.ToLower(strings.TrimSpace(provider))
	list, err := d.providers()
	if err != nil {
		return fmt.Errorf("could not fetch the provider list from Aquanode: %w", err)
	}
	var spec *api.ConnectorProvider
	names := make([]string, 0, len(list))
	for i := range list {
		names = append(names, list[i].Provider)
		if list[i].Provider == provider {
			spec = &list[i]
		}
	}
	if spec == nil {
		sort.Strings(names)
		return fmt.Errorf("%q is not a provider Aquanode stores keys for (supported: %s)", provider, strings.Join(names, ", "))
	}
	if len(spec.Fields) == 0 {
		return fmt.Errorf("the server listed no credential fields for %s", provider)
	}
	fields := map[string]string{}
	for _, f := range spec.Fields {
		name := f.Label
		if name == "" {
			name = f.Name
		}
		v, err := d.prompt(name, f.Secret)
		if err != nil {
			return err
		}
		v = strings.TrimSpace(v)
		if v == "" {
			return fmt.Errorf("%s is required", name)
		}
		fields[f.Name] = v
	}
	key, err := d.add(provider, fields)
	if err != nil {
		return fmt.Errorf("could not store the %s key: %w", provider, err)
	}
	fmt.Fprintf(d.out, "✓ Stored the %s key (fingerprint %s, status %s)\n", key.Provider, key.Fingerprint, key.Status)
	return nil
}

func keysRemove(args []string) error {
	fs := flag.NewFlagSet("keys rm", flag.ContinueOnError)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: aq keys rm <provider>")
	}
	cred, err := requireLogin()
	if err != nil {
		return err
	}
	return runKeysRemove(newControlClient(cred), positional[0], os.Stdout)
}

func runKeysRemove(client *api.Client, provider string, out io.Writer) error {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if err := client.RevokeHostedKey(provider); err != nil {
		return fmt.Errorf("could not revoke the %s key: %w", provider, err)
	}
	fmt.Fprintf(out, "✓ Revoked the %s key\n", provider)
	return nil
}
