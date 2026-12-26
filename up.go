package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Aquanodeio/aq/internal/api"
	"github.com/Aquanodeio/aq/internal/config"
)

// Template identifiers understood by the orchestrator (ogre service templates).
const (
	templateComfyUI = "comfyui"
	templateJupyter = "torch_and_jupyter"
)

// The server picks for `aq up` and `aq deploy`, and a team paying with Aquanode
// credits can still be given a Spot machine there without asking. `aq start`,
// `aq move` and `aq pods create` pick here, so for them "never" holds.
const (
	spotFlagHelp           = "Only rent a Spot machine: cheaper, and the provider can take it back at any time. Without it Spot is never rented"
	spotFlagHelpServerPick = "Only rent a Spot machine: cheaper, and the provider can take it back at any time. On your own AWS account, Spot is rented only with this flag"
)

// upOptions configures runUp. login() / up() fill in the real environment;
// tests inject a base URL, fast poll interval, and a buffer writer.
type upOptions struct {
	cred         *config.Credential
	template     string
	name         string
	gpuModel     string
	gpuCount     int
	maxPrice     float64
	provider     string
	spot         bool   // only Spot machines, which the provider can take back
	allowSpot    bool   // Spot first, then on-demand
	region       string // the provider's own region code
	showSecrets  bool
	idlePolicy   *api.IdlePolicyUpdate // nil unless the user passed --auto-stop/--warn-after/--stop-after
	out          io.Writer
	errOut       io.Writer
	pollInterval time.Duration
	timeout      time.Duration
	now          func() time.Time
	// probe reports whether the published app URL is actually serving. Tests
	// inject a deterministic stub; runUp defaults it to httpAppReady (#234).
	probe func(string) bool
	// retryUntilUp keeps asking while the server refuses with a code-less 409
	// (see up_retry.go); retryFor bounds it (0 = until a box is up or Ctrl-C).
	retryUntilUp bool
	retryFor     time.Duration
	// retryGap, retryReportEvery and interrupt are test seams; zero values use
	// the 30s gap, the 10 minute report cadence and a real Ctrl-C.
	retryGap         time.Duration
	retryReportEvery time.Duration
	interrupt        <-chan os.Signal
	// spotEvery paces Spot tries (0 = the 2 minute default); after is the
	// timer the market loop waits on, a test seam (nil = time.After).
	spotEvery time.Duration
	// lookFor and lookEvery pace the search after an unanswered create; test
	// seams (0 = 60s and 5s).
	lookFor   time.Duration
	lookEvery time.Duration
	after     func(time.Duration) <-chan time.Time
}

// up parses flags and wires the real environment into runUp.
//
// A bare `aq up` rents a plain GPU box and installs NO app. It used to default
// to ComfyUI, which made the CLI disagree with the console: the console moved
// off its app-first picker on purpose because naming ComfyUI/JupyterLab as the
// choices "made this screen read as a two-app menu instead of 'any GPU box,
// saved'" (console lib/environments/workloads.ts). `aq up --help` listing
// exactly two app flags read the same way. Apps are now opt-in on both
// surfaces: --comfyui / --jupyter.
func up(args []string) error {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	comfyui := fs.Bool("comfyui", false, "Also install ComfyUI on the box (no app is installed by default)")
	jupyter := fs.Bool("jupyter", false, "Also install Torch + Jupyter on the box instead")
	gpu := fs.String("gpu", "", "Filter to a GPU model (substring, e.g. \"RTX4090\"; case, spaces and hyphens ignored)")
	maxPrice := fs.Float64("max-price", 0, "Only rent GPUs at or below this hourly price")
	gpus := fs.Int("gpus", 0, "How many GPUs the box should have (default: 1)")
	provider := fs.String("provider", "", "Restrict to a single provider (e.g. massecompute)")
	spot := fs.Bool("spot", false, spotFlagHelpServerPick+" or --allow-spot")
	allowSpot := fs.Bool("allow-spot", false, "Try a Spot machine first, then on-demand, and take whichever is granted. The provider can take a Spot machine back at any time")
	spotEvery := fs.Duration("spot-every", defaultSpotEvery, "With --retry-until-up and --spot or --allow-spot: time between Spot tries (minimum 30s)")
	region := fs.String("region", "", "Only rent in this region, as the provider's own code (e.g. eu-west-1; see the CODE column of `aq gpus --provider <name>`)")
	name := fs.String("name", "", "Set the deployment's display name (default: an auto-generated name)")
	showSecrets := fs.Bool("show-secrets", false, "Echo the service password to stdout (hidden by default)")
	autoStop := fs.Bool("auto-stop", false, "Enable idle auto-stop on this deployment (off by default)")
	warnAfter := fs.String("warn-after", "", "With --auto-stop: warn after this much idle time, e.g. 30m")
	stopAfter := fs.String("stop-after", "", "With --auto-stop: auto-stop after this much idle time, e.g. 1h")
	retryUntilUp := fs.Bool("retry-until-up", false, "If no offer matches, retry every 30s until a box is up or Ctrl-C")
	retryFor := fs.Duration("retry-for", 0, "With --retry-until-up: stop retrying after this long, e.g. 25m")
	whenAvailable := fs.Bool("when-available", false, "Queue a bare box on the server and rent it when an offer at or under --max-price appears (needs --gpu and --max-price)")
	expiresIn := fs.Float64("expires-in", 0, "With --when-available: drop the request after this many hours (server default 72, maximum 168)")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) > 1 {
		return fmt.Errorf("expected at most one target, got %s", strings.Join(positional, ", "))
	}
	if isFlagSet(fs, "expires-in") && !*whenAvailable {
		return errors.New("--expires-in only applies with --when-available")
	}
	if err := validateRetryFlags(fs, *retryUntilUp, *retryFor, *whenAvailable, len(positional) > 0); err != nil {
		return err
	}
	if err := validateMarketFlags(fs, *spot, *allowSpot, *retryUntilUp, *spotEvery); err != nil {
		return err
	}
	if err := validatePlacementFlags(fs, *spot, *allowSpot, *region, *whenAvailable, positional); err != nil {
		return err
	}
	if *whenAvailable {
		return upWhenAvailable(fs, positional, upWhenAvailableArgs{
			comfyui: *comfyui, jupyter: *jupyter, autoStop: *autoStop, showSecrets: *showSecrets,
			warnAfter: *warnAfter, stopAfter: *stopAfter,
			gpu: *gpu, gpus: *gpus, maxPrice: *maxPrice, provider: *provider, name: *name,
			expiresIn: *expiresIn,
		})
	}

	if *comfyui && *jupyter {
		return errors.New("choose only one of --comfyui or --jupyter")
	}

	// `aq up host:<alias>` brings services up on a box that already exists,
	// which is a different act from the rest of this command: it rents nothing,
	// prices nothing, and never reaches the API. The only positional `aq up`
	// accepts is a detached host, because "up" against a marketplace box has
	// always meant "rent one" and must keep meaning exactly that.
	if len(positional) == 1 {
		alias, ok := parseHostTarget(positional[0])
		if !ok {
			return fmt.Errorf("`aq up` takes no deployment argument: it rents a new box. To bring services up on a box you already have, use `aq up host:<alias>`; got %q", positional[0])
		}
		var extra []string
		if *jupyter {
			extra = append(extra, "--jupyter")
		} else if *comfyui {
			extra = append(extra, "--comfyui")
		}
		return runDetached(detachedOptions{verb: "up", alias: alias, args: extra, out: os.Stdout, errOut: os.Stderr})
	}

	if err := validateGPUCount(*gpus); err != nil {
		return err
	}
	template := upTemplate(*comfyui, *jupyter)

	idlePolicy, err := buildUpIdlePolicy(*autoStop, *warnAfter, *stopAfter)
	if err != nil {
		return err
	}

	cred, err := config.Load()
	if err != nil {
		return err
	}
	if cred == nil || cred.Token == "" {
		return errors.New("not logged in; run `aq login` first")
	}

	return runUp(upOptions{
		cred:         cred,
		template:     template,
		name:         strings.TrimSpace(*name),
		gpuModel:     *gpu,
		gpuCount:     *gpus,
		maxPrice:     *maxPrice,
		provider:     *provider,
		spot:         *spot,
		allowSpot:    *allowSpot,
		spotEvery:    *spotEvery,
		region:       strings.TrimSpace(*region),
		showSecrets:  *showSecrets,
		idlePolicy:   idlePolicy,
		retryUntilUp: *retryUntilUp,
		retryFor:     *retryFor,
		out:          os.Stdout,
		errOut:       os.Stderr,
		now:          time.Now,
	})
}

// validatePlacementFlags refuses the --spot / --allow-spot / --region uses that would
// otherwise be dropped in silence and rent (or queue) something else.
//
// A queued request is matched on the server by GPU, count, price and provider
// only. It has no Spot or region field, so accepting the flags there would rent
// any kind of machine anywhere, unattended.
func validatePlacementFlags(fs *flag.FlagSet, spot, allowSpot bool, region string, whenAvailable bool, positional []string) error {
	regionSet := isFlagSet(fs, "region")
	var given []string
	if spot {
		given = append(given, "--spot")
	}
	if allowSpot {
		given = append(given, "--allow-spot")
	}
	if regionSet {
		given = append(given, "--region")
	}
	if len(given) == 0 {
		return nil
	}
	flags := strings.Join(given, " or ")
	if whenAvailable {
		return fmt.Errorf("--when-available cannot be combined with %s: a queued box is matched on GPU, count, price and provider only. Use --retry-until-up to wait in this terminal instead", flags)
	}
	if len(positional) > 0 {
		return fmt.Errorf("%s chooses the machine to rent; it cannot be combined with %s", flags, positional[0])
	}
	// An empty value is usually an unset shell variable. Treating it as "any
	// region" would rent somewhere the caller did not mean.
	if regionSet && strings.TrimSpace(region) == "" {
		return errors.New("--region needs a region code, e.g. eu-west-1; leave the flag out for any region")
	}
	return nil
}

// upTemplate picks the app template for `aq up` from its two app flags.
//
// Neither flag → "" → a bare GPU box with no app. This is deliberate and it is
// the whole point: an app the user did not ask for costs install time on a
// billed box, and it makes `aq up --help` read as a two-app menu — the exact
// framing the console dropped when it put the generic box first.
func upTemplate(comfyui, jupyter bool) string {
	switch {
	case jupyter:
		return templateJupyter
	case comfyui:
		return templateComfyUI
	default:
		return ""
	}
}

// buildUpIdlePolicy builds the optional `idlePolicy` body for POST
// /deployments/up from `aq up`'s --auto-stop/--warn-after/--stop-after flags.
//
// It returns nil, not a struct with everything zeroed, when the user passed
// none of the three flags. A nil IdlePolicy omits the key from the request
// entirely (`json:",omitempty"` on a pointer), which the orchestrator reads as
// "no opinion, use the defaults." The console can default its idle toggle to
// checked because the user SEES the checked box and can untick it; a CLI flag
// the user never typed is invisible, so its absence must never be read as an
// explicit "off", and it must equally never be read as an explicit "on."
func buildUpIdlePolicy(autoStop bool, warnAfterStr, stopAfterStr string) (*api.IdlePolicyUpdate, error) {
	if !autoStop && warnAfterStr == "" && stopAfterStr == "" {
		return nil, nil
	}

	var p api.IdlePolicyUpdate
	if autoStop {
		t := true
		p.AutoStopEnabled = &t
	}
	if warnAfterStr != "" {
		m, err := parsePositiveMinutes("--warn-after", warnAfterStr)
		if err != nil {
			return nil, err
		}
		p.WarnAfterMinutes = &m
	}
	if stopAfterStr != "" {
		m, err := parsePositiveMinutes("--stop-after", stopAfterStr)
		if err != nil {
			return nil, err
		}
		p.ActAfterMinutes = &m
	}
	// Same client-side mirror of the server's warn < stop rule used by
	// `aq idle set`, fail fast rather than round-trip a doomed request.
	if p.WarnAfterMinutes != nil && p.ActAfterMinutes != nil && *p.WarnAfterMinutes >= *p.ActAfterMinutes {
		return nil, fmt.Errorf(
			"--warn-after (%s) must be less than --stop-after (%s)",
			formatMinutes(*p.WarnAfterMinutes), formatMinutes(*p.ActAfterMinutes),
		)
	}
	return &p, nil
}

// runUp drives the one-command flow: ensure an SSH key → rent the cheapest
// matching GPU + bring up the env → poll until the HTTPS URL is live.
func runUp(opts upOptions) error {
	if opts.out == nil {
		opts.out = os.Stdout
	}
	if opts.errOut == nil {
		opts.errOut = os.Stderr
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.pollInterval <= 0 {
		opts.pollInterval = 5 * time.Second
	}
	if opts.timeout <= 0 {
		opts.timeout = 15 * time.Minute
	}
	if opts.probe == nil {
		opts.probe = httpAppReady
	}
	if opts.after == nil {
		opts.after = time.After
	}

	apiURL := resolveAPIURL(opts.cred)
	client := api.NewAuthed(apiURL, opts.cred.Token, opts.cred.TeamID)

	// 1. Ensure an SSH key is registered (own-key access to the box).
	sshKeyID, err := ensureSSHKey(client, opts.out)
	if err != nil {
		return err
	}

	// 2. Rent the cheapest matching GPU + bring up the env.
	if opts.template != "" {
		fmt.Fprintf(opts.out, "Renting the cheapest matching GPU and bringing up %s...\n", templateLabel(opts.template))
	} else {
		fmt.Fprintln(opts.out, "Renting the cheapest matching GPU...")
	}
	if opts.spot {
		fmt.Fprintln(opts.out, "Spot only: the provider can take this machine back at any time.")
	}
	if opts.allowSpot {
		fmt.Fprintln(opts.out, "Spot first, then on-demand. The provider can take a Spot machine back at any time.")
		// The server leaves out machines whose stock is never reported unless the
		// provider or the region is named, and AWS on-demand is one of those.
		if strings.TrimSpace(opts.provider) == "" && opts.region == "" {
			fmt.Fprintln(opts.out, "AWS on-demand is tried only with --provider aws.")
		}
	}
	req := api.UpRequest{
		Template:   opts.template,
		SSHKeyID:   sshKeyID,
		Name:       opts.name,
		GPUModel:   opts.gpuModel,
		GPUCount:   opts.gpuCount,
		MaxPrice:   opts.maxPrice,
		Provider:   opts.provider,
		Spot:       opts.spot,
		Region:     opts.region,
		IdlePolicy: opts.idlePolicy,
	}
	var ledger *createLedger
	if opts.usesMarkets() || opts.retryUntilUp {
		if ledger, err = newCreateLedger(client, opts); err != nil {
			return err
		}
		req.Name = ledger.name
	}
	if opts.usesMarkets() {
		dep, marketName, err := rentAcrossMarkets(client, opts, req, ledger)
		if err != nil {
			return err
		}
		if err := waitForBox(client, opts, dep.ID); err != nil {
			return err
		}
		printMarketLine(opts, dep, marketName)
		return nil
	}
	res, err := upWithRetry(client, opts, req, ledger)
	if err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			return err
		}
		return fmt.Errorf("could not start deployment: %w", err)
	}
	fmt.Fprintf(opts.out, "Deployment #%d created. Provisioning (this can take a few minutes)...\n", res.DeploymentID)

	// 3. Poll until the template service URL is live.
	return waitForBox(client, opts, res.DeploymentID)
}

// waitForBox polls one created deployment until it is usable.
func waitForBox(client *api.Client, opts upOptions, id int) error {
	// A bare box (no template) never publishes a template service URL, so
	// report it ready once it is provisioned rather than waiting out the
	// timeout on a URL that is never coming — same branch `aq deploy --no-app`
	// already takes.
	if opts.template == "" {
		return waitForActive(client, id, opts.out, opts.errOut, opts.pollInterval, opts.timeout, opts.now, printBareBox)
	}
	return waitForServiceURL(client, id, templateLabel(opts.template), opts.out, opts.errOut, opts.showSecrets, opts.probe, opts.pollInterval, opts.timeout, opts.now)
}

// waitForServiceURL polls a deployment until its template service URL is live,
// the deployment ends (failed/closed), or the timeout elapses. Shared by
// `aq up` and `aq deploy`.
func waitForServiceURL(
	client *api.Client,
	deploymentID int,
	label string,
	out, errOut io.Writer,
	showSecrets bool,
	probe func(string) bool,
	pollInterval, timeout time.Duration,
	now func() time.Time,
) error {
	if probe == nil {
		probe = httpAppReady
	}
	deadline := now().Add(timeout)
	first := true
	announcedURL := false
	var hostKeys hostKeyPruner
	for {
		if now().After(deadline) {
			fmt.Fprintf(out, "\nStill provisioning after %s. Check status with:\n    aq status %d\n", timeout, deploymentID)
			return errors.New("timed out waiting for the env to come up")
		}
		// Check status immediately on the first iteration; only sleep *between*
		// polls so we don't add a full interval of latency up front (#207).
		if !first {
			time.Sleep(pollInterval)
		}
		first = false

		status, err := client.DeploymentStatus(deploymentID)
		if err != nil {
			// A permanent failure (hard 4xx — auth/forbidden/not-found) will never
			// resolve, so abort fast with a diagnostic instead of spinning until the
			// timeout. Transport errors and transient 5xx hiccups keep polling (#208).
			if isPermanentStatusError(err) {
				return fmt.Errorf("could not check deployment %d status: %w", deploymentID, err)
			}
			continue
		}

		if isClosedStatus(status.Deployment.Status) {
			return endedError(deploymentID, status.Deployment)
		}
		// As soon as the address shows, ahead of the app probe: the box can be
		// reached over ssh long before its app serves.
		hostKeys.prune(errOut, status.Deployment)

		// Once the box is up, a failed/partial server-side restore is terminal:
		// `aq deploy` would otherwise relaunch the app on missing data and the
		// template URL may never appear (the orchestrator skips the app start on a
		// failed restore). Surface it now rather than spinning out the timeout
		// (#235). A plain `aq up` never restores, so restore_status is blank and
		// this is a no-op for it.
		if isActiveStatus(status.Deployment.Status) {
			if err := restoreOutcomeError(status.Deployment); err != nil {
				return fmt.Errorf("deployment %d is up but %w", deploymentID, err)
			}
		}

		creds := status.Deployment.ServiceCredentials
		if creds != nil && creds.URL != "" {
			// ACTIVE + a published service URL does NOT mean the app is reachable:
			// the orchestrator surfaces the URL before the app binds its port, so
			// reporting "ready" here makes the user click a URL that 'connection
			// refused's. Gate the ready message on an HTTP probe that the app
			// actually answers, mirroring an app-port health check (#234).
			if !probe(creds.URL) {
				if !announcedURL {
					fmt.Fprintf(out, "Service URL published, waiting for %s to start serving...\n", label)
					announcedURL = true
				}
				continue
			}
			dep := withID(status.Deployment, deploymentID)
			// Write the alias BEFORE the ready message names it, or the first
			// thing the user copies won't resolve.
			syncManagedConfigQuiet(client, errOut, []api.Deployment{dep}, 0)
			printReady(out, errOut, label, dep, showSecrets)
			return nil
		}
	}
}

// withID backfills a deployment row's id from the id we polled with, so the
// print helpers can rely on dep.ID rather than threading it separately.
func withID(dep api.Deployment, deploymentID int) api.Deployment {
	if dep.ID == 0 {
		dep.ID = deploymentID
	}
	return dep
}

// ensureSSHKey returns the id of an SSH key the user can actually SSH in with:
// it reuses a registered key ONLY when one matches the laptop's local public
// key, otherwise it registers the local key. Reusing an arbitrary account key
// (e.g. a teammate's, on a shared account) silently breaks the own-key promise —
// the box comes up with a key the user has no private half for (#203).
func ensureSSHKey(client *api.Client, out io.Writer) (string, error) {
	key, err := resolveLocalKey()
	if err != nil {
		return "", err
	}
	path, pubKey := key.PublicPath, key.PublicKey

	keys, err := client.ListSSHKeys()
	if err != nil {
		return "", fmt.Errorf("could not list SSH keys: %w", err)
	}

	// Reuse only the registered key whose content matches the local key, so the
	// provisioned box accepts the user's private key.
	if match, ok := matchRegisteredKey(pubKey, keys); ok {
		fmt.Fprintf(out, "Using your registered SSH key %q (%s).\n", match.Name, path)
		return match.ID, nil
	}

	// No registered key matches the laptop's key — register it so the user can
	// SSH in. This covers a fresh laptop and a shared/team account whose only
	// keys belong to someone else.
	host, _ := os.Hostname()
	name := host
	if name == "" {
		name = "aq"
	}
	created, err := client.CreateSSHKey(name, pubKey)
	if err != nil {
		return "", fmt.Errorf("could not register SSH key: %w", err)
	}
	fmt.Fprintf(out, "Registered your SSH key (%s).\n", path)
	return created.ID, nil
}

// matchRegisteredKey returns the registered key whose public-key content matches
// the local key, comparing only the algorithm + base64 body so a differing
// trailing comment (e.g. user@laptop vs user@ci) doesn't defeat the match.
func matchRegisteredKey(local string, keys []api.SSHKey) (api.SSHKey, bool) {
	want := publicKeyBody(local)
	if want == "" {
		return api.SSHKey{}, false
	}
	for _, k := range keys {
		if publicKeyBody(k.PublicKey) == want {
			return k, true
		}
	}
	return api.SSHKey{}, false
}

// publicKeyBody reduces an OpenSSH public key to "<algorithm> <base64>", dropping
// the optional trailing comment, so two keys that differ only by comment compare
// equal. Returns "" if the input isn't a well-formed key line.
func publicKeyBody(key string) string {
	fields := strings.Fields(key)
	if len(fields) < 2 {
		return ""
	}
	return fields[0] + " " + fields[1]
}

func templateLabel(template string) string {
	switch template {
	case templateJupyter:
		return "Torch + Jupyter"
	case "":
		// No template is now the DEFAULT for `aq up`, not an impossible case.
		// Every caller must branch before labelling; returning "ComfyUI" here
		// would silently announce an app that is not being installed.
		return "a bare GPU box"
	default:
		return "ComfyUI"
	}
}

// isPermanentStatusError reports whether a status-poll error is a permanent
// client-side failure — a hard 4xx (401/403/404) that retrying cannot fix — as
// opposed to a transient transport error or a 5xx server hiccup during
// provisioning. Polling aborts on a permanent error instead of spinning until
// the timeout with no diagnostic; it mirrors `aq login`'s abort-on-APIError but
// keeps polling through transient 5xx (#208).
func isPermanentStatusError(err error) bool {
	var apiErr *api.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status >= 400 && apiErr.Status < 500
	}
	return false
}

// isClosedStatus reports whether a deployment status is terminal (failed/closed),
// so polling can stop instead of waiting out the full timeout.
func isClosedStatus(status string) bool {
	switch status {
	case "CLOSED", "FAILED", "ERROR":
		return true
	default:
		return false
	}
}

// isActiveStatus reports whether a deployment is up and running, matching the
// ACTIVE/RUNNING check `aq deploy` uses to detect a restored box.
func isActiveStatus(status string) bool {
	switch status {
	case "ACTIVE", "RUNNING":
		return true
	default:
		return false
	}
}

// Server-side restore outcomes the orchestrator records on the deployment row
// once a snapshot restore finishes (#235).
const (
	restoreStatusSuccess = "SUCCESS"
	restoreStatusPartial = "PARTIAL"
	restoreStatusFailed  = "FAILED"
)

// restoreOutcomeError reports whether the deployment row says the server-side
// snapshot restore did NOT fully succeed, returning a user-facing error if so.
//
// `aq deploy` must report restore truth: the box reaching ACTIVE means the VM is
// up, NOT that the restore worked — a failed restore (e.g. ogre "repository does
// not exist") still leaves the box ACTIVE (#235). A blank restore_status means
// "nothing to report": a plain `aq up` never restores, and a backend that
// predates the field can't tell us — both must keep working, so only an explicit
// non-success status is treated as an error.
func restoreOutcomeError(dep api.Deployment) error {
	switch dep.RestoreStatus {
	case "", restoreStatusSuccess:
		return nil
	case restoreStatusPartial:
		msg := "the snapshot restore was incomplete, some data may be missing"
		if dep.RestoreError != "" {
			msg += " (" + dep.RestoreError + ")"
		}
		return errors.New(msg)
	default: // FAILED, or any unrecognized non-success status — fail closed
		msg := "the snapshot restore failed on the server"
		if dep.RestoreError != "" {
			msg += " (" + dep.RestoreError + ")"
		}
		return errors.New(msg)
	}
}

func printReady(out, errOut io.Writer, label string, dep api.Deployment, showSecrets bool) {
	fmt.Fprintf(out, "\n✓ %s is live:\n\n    %s\n\n", label, dep.ServiceCredentials.URL)
	printServiceCredentials(out, errOut, dep.ServiceCredentials, showSecrets, dep.ID)
	printConnection(out, dep)
	printRestoreWarnings(out, dep)
	fmt.Fprintln(out, "\nManage it in the console or run `aq whoami` to confirm your login.")
}

// printBareBox reports a no-app `aq up` box as ready. There is no service URL
// to hand back — the box IS the deliverable — so it leads with the shell and
// names the two ways to put something on it, rather than implying the run is
// incomplete.
func printBareBox(out io.Writer, dep api.Deployment) {
	fmt.Fprintf(out, "\n✓ Deployment #%d is up: a bare GPU box, no app installed.\n", dep.ID)
	printConnection(out, dep)
	printRestoreWarnings(out, dep)
	fmt.Fprintln(out, "\nWant an app on it? Re-run with --comfyui or --jupyter.")
	fmt.Fprintln(out, "Manage it in the console or run `aq whoami` to confirm your login.")
}

// printRestoreWarnings prints the server-side CUDA/vendor-skew verdict for a
// restore, when there is one. The orchestrator computes and persists
// RestoreCompatibility/RestoreWarnings on every restore, but until now no CLI
// path decoded either field — a user restoring a CUDA-12 environment onto a
// CUDA-11 box saw nothing unless the restore hard-failed. Skew stays
// non-blocking here exactly as it is server-side: the restore already reached
// ACTIVE by the time this prints, so this only warns, it never decides for the
// user. Shared by `aq up`'s printReady, `aq deploy`'s printRestored, and
// `aq import`.
func printRestoreWarnings(out io.Writer, dep api.Deployment) {
	warnings := dep.RestoreWarningMessages()
	if len(warnings) == 0 {
		return
	}
	fmt.Fprintln(out, "\n⚠ Restore compatibility warnings:")
	for _, w := range warnings {
		fmt.Fprintf(out, "  - %s\n", w)
	}
}

// printConnection prints how to get a shell on the box.
//
// It names the alias rather than `ssh root@<ip>` deliberately: the alias is what
// also works with scp, rsync, and VSCode Remote-SSH, so teaching it is what
// makes those discoverable — while printing a raw IP teaches the copy-paste
// habit `aq ssh` exists to eliminate.
func printConnection(out io.Writer, dep api.Deployment) {
	host, _, ok := sshEndpointFor(dep)
	if !ok {
		return
	}
	fmt.Fprintf(out, "\n  IP:    %s\n", host)
	fmt.Fprintf(out, "  SSH:   aq ssh %s\n", sshTarget(dep))
	fmt.Fprintf(out, "  Alias: %s   (works with ssh, scp, rsync, VSCode Remote-SSH)\n", aliasFor(dep.Name, dep.ID))
	// `SSH: aq ssh <name>` above is a promise that the command works first try.
	// It only does if aq knows which account the key landed on — so when nobody
	// recorded one, say so right here rather than letting the user find out
	// from a refused connection. Silent when the login user is known.
	if note := loginUserNote(dep); note != "" {
		fmt.Fprintf(out, "  Note:  %s\n", note)
	}
}

// sshTarget is the shortest thing the user can type to reach this box.
func sshTarget(dep api.Deployment) string {
	if name := strings.TrimSpace(dep.Name); name != "" {
		return name
	}
	return strconv.Itoa(dep.ID)
}

// printServiceCredentials prints the service username to stdout and gates the
// password behind --show-secrets. By default the password is NOT echoed to
// stdout — it would otherwise land in shell scrollback, CI logs, and tee'd
// files (ticket #204). Instead a pointer to where it lives is written to errOut
// (stderr), so a piped/redirected stdout never captures the secret.
func printServiceCredentials(out, errOut io.Writer, creds *api.ServiceCredentials, showSecrets bool, deploymentID int) {
	if creds.Username != "" {
		fmt.Fprintf(out, "  Username: %s\n", creds.Username)
	}
	if creds.Password == "" {
		return
	}
	if showSecrets {
		fmt.Fprintf(out, "  Password: %s\n", creds.Password)
		return
	}
	fmt.Fprintf(errOut, "  Password: (hidden). Re-run `aq status %d --show-secrets` to print it, or view it in the console.\n", deploymentID)
}

// maxGPUCount mirrors the orchestrator's MAX_GPU_COUNT rail. Validating here
// too is not redundant: it turns a 400 from the API into a message that names
// the flag, and it costs nothing. If the server ever raises its own cap this
// becomes the binding one — which is the safe direction for a value that
// decides how expensive a box is.
const maxGPUCount = 8

// validateGPUCount rejects a --gpus value the API would refuse anyway.
//
// Zero is the unset sentinel, not a request for zero GPUs: the flag defaults to
// 0 so an unspecified request omits the field entirely and the orchestrator
// applies its own default of one.
func validateGPUCount(n int) error {
	switch {
	case n == 0:
		return nil
	case n < 0:
		return fmt.Errorf("--gpus must be a positive number, got %d", n)
	case n > maxGPUCount:
		return fmt.Errorf("--gpus is capped at %d, got %d", maxGPUCount, n)
	default:
		return nil
	}
}
