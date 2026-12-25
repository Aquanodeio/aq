package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Aquanodeio/aq/internal/api"
	"github.com/Aquanodeio/aq/internal/config"
)

// `aq signup` creates an account without a browser. It is two steps so a script or a coding agent
// can drive it: `--email` sends a 6-digit code, `--code` finishes. On a terminal one command
// prompts for both. Between the steps only the address and the product choice are kept, on disk.

const (
	signupPendingFile = "signup-pending.json"

	lineRun    = "general"
	lineCreate = "comfy"
)

const signupUsage = "usage: aq signup --email <address> --run|--create, then aq signup --code <6 digits>"

type pendingSignup struct {
	APIURL string `json:"apiUrl"`
	Email  string `json:"email"`
	Line   string `json:"line"`
}

type signupOptions struct {
	apiURL     string
	clientName string
	email      string
	line       string // lineRun, lineCreate, or "" when not chosen yet
	code       string
	out        io.Writer
	prompt     func(label string) (string, error) // nil when nobody can answer a prompt
}

func signup(args []string) error {
	fs := flag.NewFlagSet("signup", flag.ContinueOnError)
	email := fs.String("email", "", "your email address; a 6-digit code is sent to it")
	code := fs.String("code", "", "the 6-digit code from the email; finishes the sign-up")
	runLine := fs.Bool("run", false, "Aquanode Run: your code on your own cloud accounts, which bill you directly")
	createLine := fs.Bool("create", false, "Aquanode Create: ComfyUI on prepaid Aquanode credits")
	rest, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return errors.New(signupUsage)
	}
	if *runLine && *createLine {
		return errors.New("pick one of --run and --create")
	}
	line := ""
	switch {
	case *runLine:
		line = lineRun
	case *createLine:
		line = lineCreate
	}
	host, _ := os.Hostname()
	opts := signupOptions{
		apiURL: config.APIURL(), clientName: host, out: os.Stdout,
		email: strings.ToLower(strings.TrimSpace(*email)), code: strings.TrimSpace(*code), line: line,
	}
	if hasHumanOversight(os.Getenv, isInteractiveStdin()) {
		opts.prompt = func(label string) (string, error) {
			v, err := promptFromTerminal(label, false)
			return strings.TrimSpace(v), err
		}
	}
	return runSignup(opts)
}

func runSignup(o signupOptions) error {
	cred, err := config.Load()
	if err != nil {
		return err
	}
	if cred != nil && cred.Token != "" {
		return errors.New("this CLI is already logged in (see `aq whoami`); run `aq logout` first to sign up a new account")
	}
	pending, err := loadPendingSignup()
	if err != nil {
		return err
	}
	if o.code != "" {
		if pending == nil || (o.email != "" && o.email != pending.Email) {
			return errors.New("no sign-up is waiting for that code; start with `aq signup --email <address> --run` (or --create)")
		}
		if o.line != "" {
			pending.Line = o.line
		}
		return finishSignup(o, pending)
	}

	if o.email == "" && o.prompt != nil {
		if o.email, err = o.prompt("Email"); err != nil {
			return err
		}
		o.email = strings.ToLower(o.email)
	}
	if o.email == "" {
		return errors.New(signupUsage)
	}
	if o.line == "" && pending != nil && pending.Email == o.email {
		o.line = pending.Line
	}
	if o.line == "" && o.prompt != nil {
		fmt.Fprintln(o.out, "  run     your code on your own cloud accounts, which bill you directly")
		fmt.Fprintln(o.out, "  create  ComfyUI on prepaid Aquanode credits")
		answer, err := o.prompt("Which product, run or create")
		if err != nil {
			return err
		}
		switch strings.ToLower(answer) {
		case "run":
			o.line = lineRun
		case "create":
			o.line = lineCreate
		}
	}
	if o.line == "" {
		return errors.New("say which product: --run (your code on your own cloud accounts, which bill you directly) or --create (ComfyUI on prepaid Aquanode credits)")
	}

	client := api.New(o.apiURL)
	if pending != nil && pending.Email == o.email && pending.APIURL == o.apiURL {
		// Same address again: this CLI already created the account, so it wants a fresh code.
		if err := client.ResendSignUpCode(o.email); err != nil {
			return fmt.Errorf("could not send a new code: %w", err)
		}
	} else if err := client.SignUpEmail(o.email); err != nil {
		var authErr *api.AuthError
		if errors.As(err, &authErr) && strings.HasPrefix(authErr.Code, "USER_ALREADY_EXISTS") {
			return fmt.Errorf("%s already has an Aquanode account; run `aq login` instead", o.email)
		}
		return fmt.Errorf("could not sign up: %w", err)
	}
	pending = &pendingSignup{APIURL: o.apiURL, Email: o.email, Line: o.line}
	if err := savePendingSignup(pending); err != nil {
		return err
	}
	fmt.Fprintf(o.out, "Sent a 6-digit code to %s. It works for 5 minutes.\n", o.email)
	if o.prompt == nil {
		fmt.Fprintln(o.out, "Finish with: aq signup --code <code>")
		return nil
	}
	if o.code, err = o.prompt("Code"); err != nil {
		return err
	}
	if o.code == "" {
		return errors.New("no code entered; finish later with `aq signup --code <code>`")
	}
	return finishSignup(o, pending)
}

// finishSignup verifies the code, sets the product, and pairs this CLI through the same device
// grant `aq login` uses, approving it with the session the code opened.
func finishSignup(o signupOptions, p *pendingSignup) error {
	client := api.New(p.APIURL)
	session, err := client.VerifySignUpCode(p.Email, o.code)
	if err != nil {
		return fmt.Errorf("could not verify the code: %w\n    For a new code: aq signup --email %s", err, p.Email)
	}
	// The address is verified from here on and the code is spent, so a later failure is recovered
	// with `aq login`, not with another code.
	clearPendingSignup()
	recoverable := func(err error) error {
		return fmt.Errorf("your account is ready, but connecting this CLI failed: %w\n"+
			"    Run `aq login` to connect it. In the browser, sign in with Google or GitHub, or set a password with \"Forgot password\"", err)
	}
	teamID, err := session.DefaultTeamID()
	if err != nil {
		return recoverable(err)
	}
	if err := session.SetTeamLine(teamID, p.Line); err != nil {
		return recoverable(err)
	}
	start, err := client.StartDevice(o.clientName, nil)
	if err != nil {
		return recoverable(err)
	}
	if err := session.ApproveDevice(start.UserCode, teamID); err != nil {
		return recoverable(err)
	}
	poll, err := client.PollDevice(start.DeviceCode)
	if err != nil {
		return recoverable(err)
	}
	if poll.Status != "approved" || poll.Token == "" {
		return recoverable(fmt.Errorf("unexpected pairing status %q", poll.Status))
	}
	if err := config.Save(&config.Credential{
		APIURL: p.APIURL, Token: poll.Token, TeamID: poll.TeamID, TeamName: poll.TeamName,
		KeyName: poll.KeyName, Scopes: poll.Scopes,
	}); err != nil {
		return recoverable(err)
	}
	fmt.Fprintf(o.out, "\n✓ Account created and this CLI is connected%s.\n", teamSuffix(poll.TeamName, poll.TeamID))
	if p.Line == lineCreate {
		fmt.Fprintln(o.out, "Next: `aq credits buy 10` for a payment link, then `aq up --comfyui`.")
	} else {
		fmt.Fprintln(o.out, "Next: `aq keys add <provider>` to connect a cloud account (for example runpod), then `aq run -- <command>`.")
	}
	return nil
}

func pendingSignupPath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, signupPendingFile), nil
}

func loadPendingSignup() (*pendingSignup, error) {
	path, err := pendingSignupPath()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p pendingSignup
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &p, nil
}

func savePendingSignup(p *pendingSignup) error {
	path, err := pendingSignupPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func clearPendingSignup() {
	if path, err := pendingSignupPath(); err == nil {
		_ = os.Remove(path)
	}
}
