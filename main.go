// Command aq is the Aquanode control / funnel CLI.
//
// It runs on a developer's laptop and talks to the Aquanode API to start GPU
// boxes, provision the ogre on-box agent, and restore snapshots. It is a thin
// orchestration wrapper over `ogre` (the OSS on-box agent) + the Aquanode API —
// it does not reimplement ogre.
//
// Subcommands are built out by the funnel tickets. `login` (device-grant
// pairing) ships here; deploy / up follow. See research/action/02-console-dx.md
// in the meta-repo.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime/debug"
	"strings"

	"github.com/Aquanodeio/aq/internal/api"
	"github.com/Aquanodeio/aq/internal/config"
)

// version is overridden at build time via -ldflags "-X main.version=...", which is
// how release binaries get their number. `go install github.com/Aquanodeio/aq@latest`
// sets no ldflags, so those builds fall back to the version the Go toolchain stamps
// into the build info from the module tag.
var version = "0.0.0-dev"

// resolveVersion returns the ldflags-injected version when there is one, else the
// module version recorded in the build info. Returns the dev sentinel for a plain
// `go build` from a checkout, where neither source has a real version.
func resolveVersion() string {
	if version != "0.0.0-dev" {
		return version
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok || bi.Main.Version == "" {
		return version
	}
	// A `go build` from a checkout reports "(devel)"; only a module-proxy install
	// carries a real tag.
	if bi.Main.Version == "(devel)" {
		return version
	}
	return strings.TrimPrefix(bi.Main.Version, "v")
}

func main() {
	// Label every API request `aq/<version>` so the orchestrator can tell a CLI
	// action from a scripted one. Set here rather than in the api package so the
	// ldflags-injected version stays a main-package concern.
	version = resolveVersion()
	api.Version = version

	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	cmd, args := os.Args[1], os.Args[2:]

	// Resolve the host this run will talk to ONCE, here, and apply the two
	// target rails before anything dispatches, see prodguard.go for why they
	// live at the dispatch rather than inside each command. Doing it here also
	// keeps the rails out of the run<Verb> functions the tests drive directly,
	// so no existing test's captured output changes.
	//
	// A credential that fails to load is not an error at this point: the
	// commands that need one report that themselves, with a message about
	// logging in. Here it only narrows resolveAPIURL to the env var and the
	// built-in default, which is the same host the failing command would have
	// used anyway.
	cred, _ := config.Load()
	apiURL := resolveAPIURL(cred)

	// guardCmd is cmd itself for almost every verb, but `pods` has exactly one
	// billable subcommand (`pods create`, which rents hardware just like
	// `start`/`move`) among otherwise-safe ones (a bare `aq pods` only lists).
	// Keying the two rails below on the bare top-level verb, the way `job`
	// already does, would either wrongly guard every `aq pods` or wrongly
	// leave `aq pods create` unguarded, see the billableCommands comment on
	// `job` for why that allowlist stays keyed on the top-level verb ONLY
	// when none of its subcommands rent hardware, which is no longer true
	// for pods.
	guardCmd := podsGuardCmd(cmd, args)

	if _, billable := billableCommands[guardCmd]; billable {
		var prodFlag bool
		args, prodFlag = stripProdFlag(args)
		allowProd := prodFlag || os.Getenv("AQ_ALLOW_PROD") == "1"
		overseen := hasHumanOversight(os.Getenv, isInteractiveStdin())
		if err := guardBillable(guardCmd, apiURL, args, allowProd, overseen); err != nil {
			run(err)
		}
	}
	announceTarget(guardCmd, apiURL, os.Stderr)

	switch cmd {
	case "version", "--version", "-v":
		fmt.Printf("aq %s\n", version)
	case "help", "--help", "-h":
		usage()
	case "gpus":
		run(gpus(args))
	case "signup":
		run(signup(args))
	case "login":
		run(login(args))
	case "credits":
		run(credits(args))
	case "up":
		run(up(args))
	case "deploy":
		run(deploy(args))
	case "watch":
		run(watch(args))
	case "queue":
		run(queue(args))
	case "import":
		run(importCmd(args))
	case "host":
		run(hostCmd(args))
	case "attach":
		run(attachCmd(args))
	case "release":
		run(releaseCmd(args))
	case "ssh":
		run(sshCmd(args))
	case "push":
		run(push(args))
	case "run":
		run(runCmd(args))
	case "exec":
		run(execCmd(args))
	case "logs":
		run(logsCmd(args))
	case "ls":
		run(lsCmd(args))
	case "status":
		run(status(args))
	case "save":
		run(snapshot(args))
	case "sync-now":
		run(syncNow(args))
	case "start":
		run(start(args))
	case "stop":
		run(stop(args))
	case "move":
		run(move(args))
	case "autostop":
		run(autostop(args))
	case "env":
		run(env(args))
	case "volume":
		run(volume(args))
	case "pods":
		run(pods(args))
	case "idle":
		run(idle(args))
	// `job` is a command GROUP, not three top-level verbs, and that is a
	// deliberate departure from the plan in aq#63. It asked for `aq run <job>`,
	// `aq runs <job>` and `aq logs <run-id>` — but at the time `aq run` meant
	// "push this directory to a box and run a command on it with my terminal
	// attached", and `aq logs` already tails a box. Taking either verb would
	// have broken a command people use daily, to save one word on a command
	// they use occasionally. (Since the Run build, `aq run` is the new
	// folder/repo-to-job front door and the old push-and-ssh verb is
	// `aq exec`; the group stays a group for its ls/logs/pull/rerun verbs,
	// which no top-level verb could carry without colliding again.)
	case "job":
		run(job(args))
	case "endpoint":
		run(endpoint(args))
	case "accounts":
		run(accountsCmd(args))
	case "connect":
		run(connectCmd(args))
	case "secret":
		run(secret(args))
	case "limits":
		run(limits(args))
	case "keys":
		run(keys(args))
	case "costs":
		run(costs(args))
	case "down":
		run(down(args))
	case "logout":
		run(logout(args))
	case "whoami":
		run(whoami(args))
	default:
		fmt.Fprintf(os.Stderr, "aq: unknown command %q\n\n", cmd)
		usage()
		os.Exit(1)
	}
}

// Exit codes. 1 is the catch-all for "the command failed"; a code above it is
// a SPECIFIC, documented refusal a script can branch on. Give a refusal its own
// code rather than folding it into 1: a caller that cannot distinguish "no
// build exists for your machine, and never will" from "the network blipped"
// retries forever.
//
//	1   command failed
//	11  the server has no online connector for the provider (`aq up`, `aq start`,
//	    `aq move`, jobs): start `aq connect` and retry
//	12  no ogre build is published for this platform (`aq import`)
//	13  the watch ended with no match (`aq watch --wait`, `aq watch wait`)
//	14  --timeout elapsed: the watch is still armed (same commands), or no
//	    payment was seen yet (`aq credits buy --wait`)
//	15  the team's own provider account is connected but could not be read
//	    (`aq up`, `aq deploy`, `aq start`, `aq move`, `aq gpus --provider`): could not look,
//	    never "no capacity"
const (
	exitFailure                = 1
	exitConnectorOffline       = 11
	exitNoOgreBuildForPlatform = 12
	exitWatchNoMatch           = 13
	exitWatchTimeout           = 14
	exitAccountFeedUnavailable = 15
)

// exitError carries a specific exit code out of a command. Anything that does
// not wrap one exits exitFailure.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

// run reports a command error to stderr and exits non-zero, with the error's
// own documented code when it carries one.
func run(err error) {
	if err != nil {
		err = asAccountFeedUnavailable(asConnectorOffline(err))
		fmt.Fprintf(os.Stderr, "aq: %v\n", err)
		var exitErr *exitError
		if errors.As(err, &exitErr) {
			os.Exit(exitErr.code)
		}
		os.Exit(exitFailure)
	}
}

// asConnectorOffline maps the server's 409 `connector_offline` (a multi-cloud console
// create with no online connector for the offer's provider) to its own exit
// code, the server's message, and the one thing the user can do. Anything else
// is returned unchanged. Doing it in run covers every verb that can create a
// box without each one repeating the check.
func asConnectorOffline(err error) error {
	var apiErr *api.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || len(apiErr.Data) == 0 {
		return err
	}
	var body struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(apiErr.Data, &body) != nil || body.Code != "connector_offline" {
		return err
	}
	return &exitError{
		code: exitConnectorOffline,
		err:  fmt.Errorf("%s\n    Start `aq connect` in another terminal, then run this again", apiErr.Message),
	}
}

// usageText is the top-level help. Held as a named constant rather than
// inlined into usage() so a test can read the exact bytes a user sees:
// this block states flag defaults in prose, and one of them (--ogre-port)
// silently disagreed with the constant that actually supplies it, telling
// users to pick the one port that collides with ogre's own terminal proxy.
const usageText = `aq: Aquanode control CLI

Aquanode runs ComfyUI in the cloud and keeps your setup. It also runs your
code on GPUs in your own cloud accounts.

Usage:
  aq <command> [flags]

Start here:
  1. aq gpus                                Live GPU prices, no account needed
  2. aq signup --email <you> --run          New account, no browser needed. Emails a
     aq signup --code <6 digits>            code; the second command finishes.
                                            Have an account already? aq login
  3. Aquanode Create (--create): ComfyUI on prepaid Aquanode credits.
       aq credits buy 10                    Prints a payment link to open
       AQ_ALLOW_PROD=1 aq up --comfyui      Rent a GPU with ComfyUI on it
                                            (a person at a terminal can drop
                                            AQ_ALLOW_PROD=1)
     Aquanode Run (--run): your code on your own cloud accounts. They bill you
     for GPU time, Aquanode does not.
       aq keys add runpod                   Connect a cloud account
       aq run -- python train.py            Run this folder, get ./aq-out back
  4. aq ls, aq job ls                       What is running and what it costs
     aq down <name>, aq job cancel <job>    Stop it and stop paying

Coding agents: renting a GPU spends the user's money. Agree on the GPU and the
hourly price with them before "aq run", "aq job run" or "aq up", and let them
type their own provider keys ("aq keys add") in their own terminal.

Commands:
  gpus          Browse live GPU offers across every provider (no account needed)
  signup        Create an account from the terminal with an emailed code
  login         Pair this CLI to your Aquanode account (device login)
  credits       Show the credit balance; "credits buy" prints a payment link
  up            Start the cheapest matching GPU: on your connected account (Run)
                or on Create credits
  deploy        Restore a save onto a freshly-rented GPU box
  watch         Wait for a sold-out GPU: the server watches, you get told
  queue         List or cancel boxes queued with "aq up --when-available"
  import        Capture a box you rent elsewhere into a new Aquanode volume
  host          Register a box you own or lease, and drive it with no account
  attach        Adopt a registered box into your Aquanode control plane
  release       Hand an attached box back. The box keeps running
  ssh           Open a shell on a pod (managed key + ~/.ssh/config alias)
  push          Send your working directory to a box you already rented
  exec          Push the working directory, then run a command on the box
  run           Run your code as a job: this folder (or a git repo) becomes a
                run on the cheapest fitting GPU, logs stream, outputs land
                back in ./aq-out
  logs          Read a detached run's output
  ls            List your deployments: what is running and what it costs
  status        Show a pod's status, HTTPS URL, and credentials
  save          Detached only: capture a BYO-bucket box into its own remote
  sync-now      Detached only: force a BYO-bucket box's sync tick right now
  start         Start a Stopped pod on the cheapest matching GPU
  stop          Save a pod's environment and volume, then release its machine
  move          Stop a pod, then start it again on a different GPU
  autostop      Turn a pod's stop-when-idle preference on or off
  env           Manage a pod's Environment: keep it, share it, list, delete
  volume        Manage a pod's Volume: list, duplicate, restore a point, delete
  pods          List the pods you own
  idle          View or change a DEPLOYMENT's idle-auto-stop thresholds
  job           Create, run, inspect and cancel GPU jobs
  endpoint      Create, list and inspect callable HTTP endpoints
  accounts      Store your own provider keys on this machine: add, ls, rm
  connect       Run the local executor that uses those keys for Aquanode Run
  secret        Manage team secrets: env vars and registry credentials a job
                can reference by name, never sent to the CLI as plaintext
  limits        View or set the team's spend limits (per member or API key)
  keys          Store provider keys with Aquanode for the team: ls, add, rm
  costs         Estimated spend for a period, by provider, member and API key
  down          Tear down a deployment outright, nothing saved
  logout        Remove the stored CLI credential
  whoami        Show the current login state
  version       Print the aq version
  help          Show this help

signup:
  aq signup --email <address> --run|--create
                      Emails a 6-digit code. --run is Aquanode Run (your own
                      cloud accounts), --create is Aquanode Create (ComfyUI on
                      credits). On a terminal it then asks for the code.
  aq signup --code <code>
                      Finishes the sign-up and logs this CLI in. Run the --email
                      form again for a new code.
                      There is no password: to open the console later, sign in
                      with Google or GitHub, or use "Forgot password".

credits (Aquanode Create):
  aq credits          The team's balance.
  aq credits buy <pack> [--wait|--no-wait] [--timeout 15m]
                      Print a payment link for a pack (10, 25 or 50 dollars).
                      Nothing is charged until someone pays on that page. On a
                      terminal it opens the page and waits for the payment; a
                      script prints the link and exits unless --wait is given.
                      Exit 14: no payment seen before --timeout.

accounts / connect (Aquanode Run, on your own provider accounts):
  aq accounts add <provider> [--label <name>]
                      Prompt (no echo) for the provider's key fields, save them
                      to <config dir>/accounts.json (0600) and verify them with
                      the local executor. A key that fails verification is not kept.
  aq accounts ls      Provider, label, fingerprint and verified-at. Never a key.
  aq accounts rm <provider>
  aq connect          Download or update the local executor, start it with your
                      stored accounts, and stream what it does. Ctrl-C ends the
                      session. Exit 12: no executor build for this OS/arch.

limits / keys / costs (team controls, the same as the console):
  aq limits                     List the spend limits.
  aq limits set (--member <id> | --key <id>) [--monthly-cents <n|none>] [--per-run-cents <n|none>]
                                Set or remove caps, in whole US cents.
  aq keys ls                    Provider, fingerprint, status. Never a key value.
  aq keys add <provider>        Prompt (no echo) or read stdin, one line per
                                field in the order prompted; never a flag.
  aq keys rm <provider>         Revoke the stored key.
  aq costs [--from D] [--to D] [--json]
                                Estimated spend (UTC dates, default this month).

gpus:
  aq gpus                     Browse every live GPU offer across all providers,
                              cheapest first. Works with no account. Logged in,
                              it shows your team's feed: on Aquanode Run, a
                              connected AWS account's own regions and quotas.

  --gpu <model>       Filter to a GPU model (substring, case-insensitive,
                      e.g. "B200")
  --max-price <n>     Only show offers at or below this hourly price
                      (the WHOLE offer's price, not per-GPU)
  --provider <name>   Restrict to a single provider (e.g. runpod)
  --region <name>     Filter to a region, by name or by the provider's own code
                      (substring, case-insensitive)
  --limit <n>         Max rows to print (default 20, 0 = all). With --json,
                      every match is returned unless you pass this explicitly
  --json              Print the filtered offers as JSON instead of a table

up flags:
  --name <name>      Set the deployment's display name (default: an
                     auto-generated one)
  --gpu <model>      Filter to a GPU model (substring, e.g. "RTX4090"; case, spaces and hyphens ignored)
  --gpus <n>         How many GPUs the box should have (default 1, max 8).
                     Only offers with at least this many are considered.
  --max-price <n>    Only rent GPUs at or below this hourly price
                     (the WHOLE offer's price, not per-GPU)
  --provider <name>  Restrict to a single provider (e.g. massecompute)
  --spot             Only rent a Spot machine: cheaper, and the provider can
                     take it back at any time. On your own AWS account, Spot
                     is rented only with this flag or --allow-spot. Works
                     with --retry-until-up, not with --when-available.
  --allow-spot       Try Spot first, then on-demand, and take whichever is
                     granted. Not with --spot or --when-available. AWS
                     on-demand is tried only with --provider aws.
  --region <code>    Only rent in this region, as the provider's own code
                     (e.g. eu-west-1; the CODE column of "aq gpus --provider
                     <name>"). Not with --when-available.
  --show-secrets     Echo the service password to stdout (hidden by default)
  --auto-stop        Enable idle auto-stop on this deployment (off by default)
  --warn-after <duration>  With --auto-stop: warn after this much idle time
  --stop-after <duration>  With --auto-stop: auto-stop after this much idle time

  App (optional, you get a bare GPU box if you pick neither):
  --comfyui          Also install ComfyUI
  --jupyter          Also install Torch + Jupyter instead

  Retry in this terminal (rents only when a box is up, nothing queued):
  --retry-until-up   When no offer matches (the server refuses with a plain 409),
                     ask again every 30s until a box is up or you press Ctrl-C.
                     A line prints on the first refusal, then every 10 minutes.
                     A 402 or a refusal that carries a code stops at once.
                     Every try uses one name (--name, else one aq makes up). If
                     a request gets no clear answer, aq looks for a deployment
                     with that name for at least a minute, follows it if it is
                     there, and only then tries again. Not with --when-available.
                     With --spot or --allow-spot it also waits through a Spot
                     refusal. A quota, a missing permission or a missing Spot
                     role ends that market only; the other keeps trying. If a
                     deployment fails without a known reason it stops, because
                     a machine may exist.
  --spot-every <duration>  With --retry-until-up and --spot or --allow-spot:
                     time between Spot tries (default 2m, minimum 30s). Each
                     refused Spot try leaves a failed deployment in your list.
                     Without --region each try asks the next region that has a
                     match, best availability first, then goes around again. A
                     region your quota blocks is left out.
  --retry-for <duration>  With --retry-until-up: stop after this long, ending
                     with a line saying "no offer matches". Nothing is rented.

  Wait for supply (rents unattended, so the price ceiling is mandatory):
  --when-available   Instead of renting now, queue a bare box ON THE SERVER. It
                     is rented the moment an offer is at or under --max-price.
                     Needs --gpu (exact model name, see "aq gpus") and
                     --max-price. Does not wait: it prints a queue id and
                     exits. Refuses --comfyui, --jupyter, --auto-stop,
                     --warn-after, --stop-after, --show-secrets, --spot,
                     --region and host: targets (a queued box is bare, with idle auto-stop off).
                     --gpus is matched EXACTLY here, not "at least".
  --expires-in <hours>  With --when-available: drop the request after this many
                     hours (default 72, maximum 168)

deploy flags:
  --name <name>      Set the deployment's display name (default: an
                     auto-generated one)
  --snapshot <id>    Save to deploy (id from aq / the console, e.g. ext-42)
  --gpu <model>      Filter to a GPU model (substring, e.g. "RTX4090"; case, spaces and hyphens ignored)
  --gpus <n>         How many GPUs the box should have (default 1, max 8).
                     Only offers with at least this many are considered.
  --max-price <n>    Only rent GPUs at or below this hourly price
                     (the WHOLE offer's price, not per-GPU)
  --provider <name>  Restrict to a single provider (e.g. massecompute)
  --spot             Only rent a Spot machine: cheaper, and the provider can
                     take it back at any time. On your own AWS account, Spot
                     is rented only with this flag.
  --show-secrets     Echo the service password to stdout (hidden by default)

  App (optional, relaunches ComfyUI by default; --no-app restores data only):
  --comfyui          Relaunch ComfyUI on the restored data
  --jupyter          Relaunch Torch + Jupyter on the restored data instead
  --no-app           Restore only, do not relaunch an app

watch:
  A sold-out GPU: aq watch arms a watch ON THE SERVER, which re-checks the
  market every 30 to 120 seconds and emails you once when a matching offer
  appears. It survives a closed laptop. It rents nothing. To rent the moment
  supply appears, use "aq up --when-available" instead.

  aq watch --gpu <model> [flags]
                             Arm a watch and print its id on stderr
  aq watch list [--json]     List your active watches
  aq watch wait <id> [--timeout <dur>] [--json]
                             Block until that watch resolves
  aq watch cancel <id>       Stop a watch

  --gpu <model>       GPU model, spelled as "aq gpus" shows it (required). The
                      server matches the name exactly; aq fixes the letter
                      case from the live feed and warns when the name is not
                      in it (it still arms: a sold-out model can leave the feed)
  --gpus <n>          GPUs the offer must have (default 1). Matched EXACTLY,
                      not "at least": a 2-GPU offer does not satisfy 1
  --provider <name>   Only count offers from this provider (e.g. runpod)
  --tier <tier>       Only count offers of this tier: datacenter or community
  --max-price <n>     Only count offers at or below this hourly price (the
                      WHOLE offer's price, not per-GPU; default: any price)
  --expires-in <hours>  Give up after this many hours (default 72, maximum 168)
  --wait              After arming, block until the watch resolves
  --timeout <dur>     With --wait: stop waiting after this long, e.g. 30s or
                      30m. The watch stays armed on the server
  --json              Print the watch row as one JSON object on stdout (the
                      only thing on stdout); the id is also on stderr

  Waiting polls the one row every 15 seconds. A network error or a 5xx does not
  end the wait (it is reported once, then once more on recovery); a 401, 403 or
  404 does. Ctrl-C leaves the watch armed. Exit codes: 0 matched, 13 ended with
  no match (expired or cancelled), 14 --timeout elapsed and the watch is still
  armed: run "aq watch wait <id>" to pick it up.

queue:
  The boxes "aq up --when-available" has queued, waiting for supply.

  aq queue list [--json]     id, GPU, count, provider, price ceiling, expiry
  aq queue cancel <id>       Cancel a queued box. Nothing is rented for it

import:
  Run ON a box you already rent somewhere else (RunPod, Vast, your own
  hardware). Captures its /workspace-equivalent data into a new Aquanode
  Volume. Survey-first: aq shows exactly what it will and won't capture, and
  asks before anything is uploaded. This never rents anything itself. Attach
  the resulting volume to a pod (any built-in environment) from the console
  to bring it online.

  aq import                 Survey, confirm, capture, and register the volume
  aq import --dry-run       Survey and print the plan; capture/upload nothing
  aq import --include <path>  Add a path to capture (repeatable)
  aq import --exclude <path>  Drop a detected path from capture (repeatable)
  aq import --name <name>   Name the resulting volume (default: from hostname)
  aq import --yes           Skip the interactive confirmation
  aq import --resume <volume-id>
                             Resume an import that started but didn't finish
                             (e.g. the upload credentials expired mid-capture).
                             Re-mints write credentials and re-runs the
                             capture into the exact same storage location:
                             restic dedups what already landed, so this never
                             restarts from zero and never bills a second,
                             parallel volume for the same box.

host / attach / release (boxes we never provisioned):
  Two modes for a machine you already own or lease, sharing one artifact format.

  DETACHED: your box, no control plane, no Aquanode account required. aq drives
  ogre on the box over your own ssh session, and ogre's CLI reaches its daemon on
  loopback, so the box needs no inbound connectivity from us at all. Nothing in
  detached mode contacts the Aquanode API.

  aq host add <alias> --ssh ubuntu@1.2.3.4
                             Survey the box, verify ogre's daemon answers on
                             loopback, and register it locally. Survey-first:
                             you see what aq found before anything changes.
                             --ssh root@1.2.3.4 works too; if the box refuses
                             root SSH (common on stock cloud images), name its
                             real user there or with --ssh-user.
  aq host add … --dry-run    Survey and print the plan; write nothing, anywhere
  aq host ls                 List registered boxes
  aq host rm <alias>         Forget a box. The box itself is untouched.

  --identity <path>    Private key to authenticate with (default: aq's own)
  --mount-path <dir>   Workspace root on the box (default: /workspace)
  --ogre-port <n>      Port ogre listens on once attached (default: 8444)
  --ogre-binary <path> Upload this Linux x86_64 ogre when the box has none.
                       There is no public ogre installer, so aq will not
                       download one: it installs the binary you name, or
                       refuses.

  Then address the box as "host:<alias>" from any box-facing verb:
    aq ssh host:lease-a              aq push host:lease-a
    aq exec host:lease-a -- nvidia-smi    aq logs host:lease-a
    aq status host:lease-a           (ogre status, read from the box)
    aq save host:lease-a             (ogre snapshot, into your own bucket)
    aq sync-now host:lease-a         (ogre push, to your configured remote)
    aq up host:lease-a               (bring services up in place; rents nothing)

  ATTACHED: your box, our control plane. The box becomes a deployment we never
  provisioned and gains the console, environment/volume history, sharing, teams,
  metrics and jobs.

  aq attach <alias>          Adopt a registered box (needs a login)
  aq attach <alias> --dry-run
                             Print the plan; write nothing on the box and
                             create nothing in Aquanode
  aq attach <alias> --yes    Skip the confirmation
  --host <addr>              Address our orchestrator should dial
                             (default: the box's ssh host)

  Attach reaches the box one way only: a public address, the port open inbound
  from our infrastructure, TLS pinned. It probes before it commits, and a box it
  cannot reach is NOT attached: the failure is reported with the probe's own
  reason and the box stays fully usable in detached mode.

  Attach requires ogre's listen port and the port we dial to be THE SAME port:
  there is no separate dial port. On a port-mapped box (most container-pool
  marketplace listings: simplepod, vast.ai and similar, where sshd and the
  workload get remapped external ports and 8443 inbound does not reach the same
  8443 the box listens on) that equality can never hold, so attach cannot work
  there no matter which port you pass. This is a direct-connectivity-only
  design choice, not a bug: it is scoped to boxes with a real public IP and an
  inbound path to it (bare metal, most VM-pool providers). Detached mode has no
  such requirement: it needs no inbound connectivity at all.

  Everything aq writes on your box goes inside "# BEGIN aquanode" markers, and
  aq refuses to write to any file it could not first read. Your existing
  authorized_keys is never replaced.

  One attached box is ONE deployment running ONE pod at a time. Aquanode
  cannot partition a multi-GPU box into several independent pods: the whole
  box attaches as a single target. That does not exist in either mode.

  aq release <alias>         Hand an attached box back: Aquanode revokes its
                             credentials and drops its deployment row. The box
                             KEEPS RUNNING and no provider is ever contacted:
                             this is not a terminate. (--keep-host keeps the
                             box in your registry for detached use.)

  Detached does: capture, restore, pods, run/logs/ssh/sync, ogre up
  templates, BYO bucket.
  Attached adds: teams and RBAC, environment sharing ("aq env share"), the
  console, jobs and aq job run, cross-provider burst, live GPU prices.
  Neither does: splitting one box across several independent pods.

ssh:
  aq ssh                     Open a shell on your only live deployment
  aq ssh <name|id>           Open a shell on a deployment by --name or id
  aq ssh <name> -- <cmd…>    Run a command on the box instead of opening a shell

  --print            Print the ssh command that would run, and exit
  -L <spec>          Forward a local port, e.g. 8888:localhost:8888 (repeatable)
  --user <name>      Override the login user (default: root)

  aq manages ~/.ssh/aquanode.config (included from your ~/.ssh/config) with one
  "aq-<name>" alias per live box, so ssh, scp, rsync, and VSCode Remote-SSH all
  work with that alias and no aq involved. If you have no SSH key at all, aq
  generates a passphrase-less one at ~/.ssh/aquanode_ed25519.

push / exec:
  The local-code loop on a box you already rent: edit on your laptop,
  execute on the GPU. Both send a directory tree over the same managed
  "aq-<name>" alias ssh uses, nothing new to authenticate, and scp/rsync
  against that alias keep working too.

  aq push [name|id]           Send the current directory to /workspace
  aq exec [name|id] -- <cmd>  Send it, then run <cmd> in it with the terminal
                              attached (Ctrl-C reaches the remote process)

  --from <dir>       Local directory to send (default: the current directory)
  --to <dir>         Destination on the box (default: /workspace, absolute)
  --exclude <pat>    Skip paths matching this pattern (repeatable)
  --no-default-excludes
                     Send .git, node_modules, __pycache__ and friends too;
                     by default they are skipped
  --include-secrets  Also send .env, SSH keys, credentials.json and other
                     credential-shaped paths; by default they are skipped and
                     the skip is reported on stderr
  --delete           Make the remote tree mirror the local one, deleting what
                     you deleted. Needs rsync on the box.
  --print            Print the command that would run, and exit

  exec also takes:
  --dir <dir>        Directory to run in (default: the push destination)
  --no-push          Run without sending anything first
  --detach           Start it and return. The run keeps going after you
                     disconnect; read it back with "aq logs". Prints the run
                     id on stdout so you can capture it.
  --then-stop <duration>
                     Valid only with --detach. After the run launches, arm
                     idle auto-stop on its deployment for this act-after
                     window (e.g. 1h): it stops once this command has
                     finished AND nothing has run and nobody has used the box
                     for that long, not the instant the process exits. Off unless you ask for it,
                     each run that wants it opts in for itself.

  A .aqignore file in the directory you send adds exclude patterns, one per
  line, "#" for comments.

  Transport: rsync when both ends have it (only changed files move), otherwise
  tar over ssh, which re-sends the whole tree. aq prints which one it used.

ls / logs:
  aq ls                      Live deployments: id, name, status, GPU, provider,
                              hourly rate and age
  aq ls --all                Include closed and failed ones
  aq ls --json               The same rows as a JSON array

  The rate column always names its currency (e.g. "0.4200 USD"). It is the
  provider's own denomination, which is not always dollars.

  aq logs [name|id]          Print the most recent detached run's output
  aq logs --run <id>         Read one specific run
  aq logs --list             List this box's runs, their state, and command
  -f                         Keep streaming as the run writes more
  -n <lines>                 Trailing lines to show (default 200)
  --dir <dir>                Working directory the run was launched in
                              (default: /workspace)

idle:
  A PER-DEPLOYMENT idle-auto-stop policy (warn/stop thresholds, GPU idle %).
  It always outranks a pod's own "aq autostop" preference above, see
  "autostop" for how the two differ.

  aq idle status <name|id>   Show the deployment's idle-auto-stop policy and
                              its current live verdict (ACTIVE / IDLE / UNKNOWN)
  aq idle set <name|id>      Update the policy (only the flags you pass change)

  --warn-after <duration>   Warn after this much idle time, e.g. 30m, 1h
  --stop-after <duration>   Auto-stop after this much idle time, e.g. 1h
  --gpu-threshold <percent> GPU use at or below this does not count as activity
  --on / --off              Enable / disable idle auto-stop

run:
  The front door: point at code, get results. "aq run" packs the current
  folder (respecting .gitignore and .aqignore), refuses secret-looking
  filenames, uploads it, creates a job, streams the build and run log, and
  downloads the outputs. A run takes minutes: the box boots, your
  dependencies build or restore from cache, then your command runs.

  aq run -- <cmd>                    This folder, cheapest fitting GPU
  aq run --gpu 24GB -- <cmd>         Any GPU model carrying exactly 24GB of
                                     VRAM (also 8,10,12,16,32,48,80,96,141,
                                     180,192,288GB); or an exact model name:
                                     aq run --gpu RTX4090 -- <cmd>
  aq run --git <url> [--ref <ref>] -- <cmd>
                                     Clone a public repo instead of
                                     uploading this folder
  aq run --out DIR -- <cmd>          Download outputs into DIR
                                     (default: ./aq-out/<runId>)

  --gpu <size|model>        GPU size or exact model name; default: any model,
                            cheapest wins. An unknown size is refused with
                            the accepted sizes listed.
  --out <dir>               Where the run's outputs land (default:
                            ./aq-out/<runId>)
  --git <url>               Clone a public https repo instead of uploading
                            this folder; a private repo names its credential
                            secret in --secret
  --ref <ref>               Git ref to check out (default: the default branch)
  --secret <name>           Name of an "aq secret set --type env" secret to
                            inject into this run (repeatable); a private
                            --git repo names its credential secret here
  --name <name>             Run name (default: the folder or repo name)
  --include-secret-files    Also upload files named like secrets (.env,
                            private keys, *.pem); refused by name without it

  Ctrl-C detaches your terminal from the log stream; the run itself keeps
  going (check "aq job ls"). Outputs of a succeeded run are downloaded into
  --out automatically.

job:
  A job is one execution: "aq job run" submits a command, it runs to
  completion (succeeded/failed/unservable/cancelled), and running it again
  makes a NEW job (aq job rerun), never a second run bolted onto the first.
  Everything lives under "aq job": "aq run" is the newer front door that
  turns a folder or git repo into a run (see "run" below), and "aq logs"
  tails a box; there is no top-level room left for the job verbs without
  colliding with those.

  aq job run <pod> <version> -- <argv...>
  aq job run --image <ref> -- <argv...>
  aq job run --git <url> [--ref <ref>] -- <argv...>
  aq job run --upload <dir> -- <argv...>
                              Create a job AND start it in one call: a pod
                              version you saved, a container image, a git repo
                              cloned into /workspace/src, or a folder packed
                              (respecting .gitignore and .aqignore) and
                              uploaded. Prints the run id and streams its log
                              until the run ends, exiting non-zero if it did
                              not succeed. A source without a recipe states
                              its entrypoint after a bare "--".

  --name <name>             Job name (default: the source's own name)
  --detach                  Print the created job's id and exit immediately,
                            instead of streaming its log to completion
  --on <alias>              Pin it to a box you already attached (aq attach
                            <alias>) instead of renting hardware; that box
                            bills nothing
  --secret <name>           Inject an "aq secret set --type env" secret into
                            the job's Run (repeatable)
  --checkpoint-path <path>  Path ogre snapshots so a reclaimed or price-hopped
                            run can resume (repeatable). Optional: with none
                            named, the platform checkpoints /workspace
  --checkpoint-exclude <path>
                            Path left out of the checkpoint snapshot, e.g. a
                            venv or a cache dir (repeatable)
  --output-path <path>      Absolute path inside the box the command writes its
                            results into (default: /outputs). Used whenever a
                            command is given after "--"
  --install-requirements    Wrap the command (after "--") to install a
                            declared requirements.txt before running it: copy
                            /inputs into /workspace, "pip install -q -r
                            requirements.txt", then exec the command. Same
                            wire contract the console's own toggle composes
  --git <url>               A public https git repo URL, used instead of the
                            other sources; cloned on the box into
                            /workspace/src. A private repo's credentials
                            arrive via a team secret named in --secret
  --ref <ref>               Git ref to check out with --git (default: the
                            repo's default branch)
  --upload <dir>            A local folder packed into a tarball and uploaded
                            as the source; secret-looking filenames are
                            refused by name, and anything over the 2 GiB
                            upload limit is refused with the limit named
  --include-secret-files    With --upload: also pack files named like
                            secrets (.env, private keys, *.pem)
  --notebook <path>         A .ipynb inside the git/upload source, named
                            relative to it, run headless (jupyter nbconvert)
                            as the entrypoint instead of a command after
                            "--"; its outputs land in the outputs path like
                            any run
  --port <n>                Refused: a job that serves HTTP is an endpoint,
                            create it with "aq endpoint create --port" instead

  Image/git/upload-source jobs:
  --image <ref>             A public or private image ref, used instead of the
                            other sources
  --registry-secret <name>  Name of an "aq secret set --type registry" secret
                            to pull a private --image with (image jobs only)
  --gpu-model <name>        Exact marketplace GPU model name (see "aq gpus")
                            the job may run on (repeatable). A git/upload job
                            with none named runs on any model, cheapest wins
  --any-gpu                 Explicit opt-in: run on any GPU model the market
                            currently offers, instead of naming one
  --gpu-order <mode>        With two or more --gpu-model, prefer them in the
                            order given ("ordered") or cheapest-first
                            ("cheapest", the default)
  --gpus <n>                How many GPUs the job's box should have: one of
                            1, 2, 4 or 8 (default: 1)
  --disk-gb <n>             Disk size in GB for an --image job (default: 100)

  aq job ls                   List your jobs: name, status, GPU, duration
                              and cost. "UNSERVABLE" means Aquanode could not
                              get the run a machine at all — it does NOT mean
                              your own code failed.
  aq job logs <job> [-f] [--attempt N]
                              Print the job's run's log. -f keeps printing as
                              it is written. A run that moved to another
                              machine has several attempts; --attempt picks
                              one, and the default is the latest rather than
                              all of them concatenated, which would put the
                              timestamps out of order in the middle.
  aq job cancel <job>          Stop the job's run. Billing stops when the
                              machine started only for it is released.
  aq job pull <job> [dest]     Download the job's run's landed artifacts (its
                              log object and every declared output) into dest
                              (default: "./<job>-<runId>/"), one file per
                              artifact key. Re-running skips a file already
                              downloaded at the same size, so an interrupted
                              pull picks up where it left off.
  aq job rerun <job>           Make a NEW job that reruns this one's spec
                              (same source, hardware, secrets). Prints the
                              new job's id; watch it with "aq job logs".
  aq job rm <job>              Remove a job.

endpoint:
  The service-shaped half of the Jobs vocabulary: an image with a port,
  callable over HTTP, instead of a batch command run. A SEPARATE top-level
  group from "aq job" — "aq job create" has no way to publish a port at all,
  it refuses --port by name.

  aq endpoint create --image <ref> --port <p> [--path /] --gpu-model <name>
                              Make an image callable over HTTP. Entrypoint on
                              the wire is always
                              {kind:"http", port, path, method:"POST", resultMode:"inline"}.

  --name <name>              Endpoint name (default: derived from the image ref)
  --image <ref>              A public or private image ref (required)
  --port <n>                 Port inside the box the image's own server
                            listens on (required)
  --path <path>              Path this endpoint's caller POSTs to (default: /)
  --gpu-model <name>         Exact marketplace GPU model name (see "aq gpus")
                            this endpoint may run on (repeatable; required)
  --disk-gb <n>              Disk size in GB (default: 100, matching the
                            console's Endpoints form)
  --max-instances <n>        Maximum concurrent instances this endpoint may
                            run (required)
  --keep-warm                Keep one instance running between calls instead
                            of scaling to zero (sends minInstances: 1)

  aq endpoint list            List your endpoints: id, name, status, and how
                              many instances are running out of the max.
  aq endpoint url <name|id>   Print the endpoint's callable URL verbatim
                              (POST to it with an "x-job-token", see
                              "aq job run" for how a token holder calls it).

secret:
  Team secrets: env vars and private-registry credentials a job can reference
  by NAME. A value is written once and never read back, by aq or anyone else:
  "aq secret list" shows names and metadata only.

  aq secret set <name> --type env --value <value>
                              Store an env secret. --value can be omitted to
                              read the value from stdin instead (it never
                              lands in shell history or a process list that
                              way). <name> must be a valid env var identifier,
                              since it IS the env var key a job's runs see.
  aq secret set <name> --type registry --server <host> --username <user> --token <token>
                              Store a private-registry credential (PAT or
                              password). <name> here is just a label.
  aq secret list              List secret names, types and rotation dates.
                              Never prints a value.
  aq secret rotate <name|id> --value <value>
                              Replace an env secret's stored value.
  aq secret rotate <name|id> --server <host> --username <user> --token <token>
                              Replace a registry secret's stored credential.
  aq secret rm <name|id>      Delete a secret. A job still referencing it
                              starts failing that reference at its next run.

status / save / sync-now / start / stop / move / autostop /
pods / down:
  A pod is a GPU plus its config (name, GPU choice, ports, which Environment,
  which Volume). It has no versions of its own: Start / Stop / Move / Delete
  are the only pod-level verbs. Rolling back what you installed is an older
  Environment version ("aq env"); rolling back your data is an older Volume
  point ("aq volume"). Neither touches the other.

  aq status <name|id>        Re-check a provisioning or running pod
                             (add --show-secrets to print the password)
  aq save host:<alias>       Detached only: capture a BYO-bucket box into its
                             own configured remote (ogre's own snapshot verb).
                             A managed pod saves its environment and volume
                             automatically on every "aq stop" instead: there
                             is no save button or lineage for one any more.
  aq sync-now host:<alias>   Detached only: force a BYO-bucket box's sync tick
                             right now instead of waiting for its own
                             schedule; it runs no scheduler of its own. A
                             managed pod's volume ticks itself on a
                             leader-elected schedule with no button to force.
  aq start <name|id>         Start a Stopped pod, on any matching GPU (not
                             necessarily the one it last ran on).
                             (--gpu <model>, --max-price <n>, --provider
                             <name>, --gpus <n>; no flags = cheapest anywhere)
                             Spot machines are skipped unless you pass --spot,
                             which rents only those. AWS on-demand machines are
                             tried only with --provider aws: AWS tells us
                             whether one is free only when we try to rent it.
  aq stop <name|id>          Save the pod's environment and volume (both
                             confirmed), then release its machine. The pod
                             keeps its config and history; bring it back with
                             "aq start". Never closes before both saves land.
  aq move <name|id> [flags]  Stop the pod, then start it again on a different
                             GPU. A failed Start after the Stop leaves the pod
                             Stopped with its data intact, never mid-air.
                             (same flags as "aq start"). Onto Spot or an AWS
                             on-demand machine, which may turn out not to be
                             free, it warns and asks first; --yes skips the
                             question
  aq autostop <name|id> on|off
                             Turn this POD's stop-when-idle preference on or
                             off, using the platform's default idle
                             thresholds. This is NOT "aq idle" above: idle
                             policy is a per-DEPLOYMENT threshold config that
                             always outranks this, and this carries no
                             thresholds of its own: use "aq idle set" to
                             change WHEN idle counts as idle, and this to
                             turn auto-stop on pods on/off at all.
  aq pods create <name> --env <name|id> [flags]
                             Start a new pod from an Environment (same machine
                             flags as "aq start"; "aq pods create -h" for all).
  aq pods                    List the pods you own: name, whether it's
                             running, current environment, and size.
  aq down <name|id>          Tear a deployment down outright: nothing is
                             saved and it cannot be resumed. This is the
                             lower-level "kill this box" escape hatch;
                             "aq stop" is the everyday, always-saved verb.

env:
  A pod's Environment is everything OUTSIDE /workspace: base image, installed
  packages, startup script. It saves silently with the pod's config on every
  Stop and never needs a click: it only becomes a visible, named thing when
  you Keep or Share it.

  aq env keep <name|id> <name>
                             Name the pod's current environment so it lists
                             under Yours in the New pod picker and survives
                             pod deletion. Mints nothing by itself.
  aq env share <name|id> [--version <id>]
                             Share one version of an environment: mints the
                             next version if the pod changed since the last
                             one (a fresh capture first on a Running pod),
                             then returns a link. Absent --version shares the
                             latest. Refuses if the startup script contains a
                             secret shape (hf_, sk-, AKIA, a PEM header, ...).
  aq env ls                  List environments you can pick from: Built-in,
                             Yours (kept or previously shared), and Shared
                             with you.
  aq env ls <name|id>        List one pod's or one environment's versions
                             (id, version, created, what's included/left out).
  aq env rm <id>             Delete a kept or shared environment. Breaks
                             nothing running; existing share links stop
                             working.

volume:
  A pod's Volume is /workspace: your code, checkpoints, datasets. It has
  automatic history, one point per Stop, and no manual save button.

  aq volume ls                List your volumes: name, size, attached pod.
  aq volume ls <id>            One volume's detail and history (points, with
                             what created each one: pod stopped, auto-stopped).
  aq volume dup <id> <name>   Duplicate a volume: an honest fork, writes never
                             merge back. Attach the copy to a different pod.
  aq volume restore <id> <pointId>
                             Roll the volume back to an earlier point. Refused
                             while the volume is attached to a running pod.
  aq volume rm <id>           Delete a volume and its whole history. Refused
                             while attached.

Environment:
  AQ_API_URL      Aquanode API base (default https://server.aquanode.io/api/v1)
  AQ_CONFIG_DIR   Credential directory (default <user-config-dir>/aq)
  AQ_SSH_KEY      Private key to use for box access (default: your ~/.ssh key,
                  else aq's managed ~/.ssh/aquanode_ed25519)
  AQ_NO_BROWSER   Set to skip auto-opening the approval URL
  AQ_ALLOW_PROD   Set to 1 to allow "aq up"/"aq deploy"/"aq start"/"aq move" to
                  rent hardware (also "aq up --when-available") on a non-local host from a script or other
                  non-interactive shell. Same effect as passing --prod.
                  Typing at a terminal needs neither.

Exit codes:
  1               The command failed
  11              A create on Aquanode Run found no online connector
                  for the provider (the server's 409 connector_offline): start
                  "aq connect" on the machine that holds the key, then retry
  12              "aq import": Aquanode publishes no ogre build for this
                  machine's OS/architecture, so aq cannot survey the box from
                  here. Retrying will not help
  13              "aq watch --wait" / "aq watch wait": the watch ended with no
                  match (it expired or was cancelled)
  14              "aq watch --wait" / "aq watch wait": --timeout elapsed while
                  the watch is still armed on the server. Not a failure of the
                  watch: run "aq watch wait <id>" to pick it up
  15              Your own provider account is connected, but Aquanode could not
                  read it, so nothing is known about supply and nothing was
                  rented ("aq up", "aq deploy", "aq start", "aq move",
                  "aq pods create", "aq gpus --provider"). The message says why.
                  "aq up --retry-until-up" keeps trying instead
`

func usage() {
	fmt.Fprint(os.Stderr, usageText)
}
