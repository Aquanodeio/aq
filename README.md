# aq — Aquanode control CLI

[![License: Apache 2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)
[![DCO](https://img.shields.io/badge/contributions-DCO%20signed--off-green.svg)](CONTRIBUTING.md)

`aq` is the command-line client for **[Aquanode](https://www.aquanode.io)**. It runs on
your laptop and talks to the Aquanode API to **start a GPU box, run your code, and
restore a snapshot**.

It is a thin orchestration wrapper over the Aquanode API and does not reimplement
any of the box-side provisioning itself.

**What Aquanode is:** Aquanode runs ComfyUI in the cloud and keeps your setup. It also runs your code on GPUs in your own cloud accounts.

- **Aquanode Create:** Rent a GPU with ComfyUI installed. Your nodes and models are there next time.
- **Aquanode Run:** Run your code on a GPU from your own cloud accounts, with no setup.

`aq up` rents on the cloud account you connected (Run). On Create, `aq up --comfyui`
rents a ComfyUI machine on your Create credits.

Docs: **[docs.aquanode.io](https://docs.aquanode.io/docs)** · Live GPU pricing in the
browser: **[aquanode.io/gpu-index](https://www.aquanode.io/gpu-index)**

**No account? Run `aq gpus`.** Bare, it prints a market-summary table, one row
per GPU model, cheapest per-GPU rate first, with how many providers and offers
back it, with nothing installed or configured beyond the binary. Add a filter
(`--gpu`, `--provider`, `--region`, `--max-price`) or `--json` and it switches to
a per-offer table listing every individual offer that matches, for example:

```console
$ aq gpus --gpu L4 --limit 8
GPU  GPUS  VRAM  PROVIDER  REGION        AVAIL  $/GPU-HR  $/HR TOTAL  TYPE  CODE
L4   1     23GB  aws       Ohio, US      0      0.5545    0.5545      spot  us-east-2
L4   1     23GB  aws       Ohio, US      0      0.7046    0.7046      spot  us-east-2
L4   1     24GB  runpod    Iceland       0      0.7590    0.7590      -     EUR-IS-1
L4   1     24GB  runpod    Iceland       0      0.7590    0.7590      -     EUR-IS-2
L4   1     24GB  runpod    Georgia, US   0      0.7590    0.7590      -     US-GA-2
L4   1     24GB  runpod    Missouri, US  0      0.7590    0.7590      -     US-MO-2
L40  1     48GB  runpod    -             0      0.7590    0.7590      -     -
L4   2     24GB  runpod    -             0      0.7590    1.5180      -     -
showing 8 of 167 offers; use --limit 0 for all
```

That table prints two price columns, `$/GPU-HR` and `$/HR TOTAL`, because the
marketplace's raw rate is a whole-offer total for every provider except Akash
(whose feed reports an already-per-GPU rate); both columns are normalized so
they mean the same thing for every provider, and `--max-price` filters on
`$/GPU-HR`. `TYPE` says `spot` on a machine the provider can take back at any
time, and `CODE` is the provider's own region code, the value `aq up --region`
takes. Logged in, `aq gpus` shows your team's own feed instead: on Aquanode Run,
a connected AWS account's own regions and quotas. `aq login` is the next step once you've found a box worth renting.

## Capabilities

`aq` is a complete, production-ready CLI for managing Aquanode GPU deployments:

- **`aq gpus`** — cheapest rate per GPU model across every provider at a glance; add a filter to see individual offers; works with no account
- **`aq signup`**: create an account from the terminal with a code sent to your email, no browser needed
- **`aq login`** — pair the CLI to your Aquanode account via device-login
- **`aq credits`**: show the credit balance; `aq credits buy <pack>` prints a payment link (Aquanode Create)
- **`aq up`**: rent the cheapest matching GPU (on your connected account, or on Create credits), provision it, and bring up a working environment (ComfyUI, Jupyter, or custom snapshot) in one command
- **`aq watch` / `aq queue`**: wait for a sold-out GPU on the server (a watch that tells you, or `aq up --when-available` that rents it for you) and manage what you queued
- **`aq deploy`**: restore a snapshot onto a freshly-rented GPU box
- **`aq import`**: run on a box you already rent elsewhere and capture its data into a new Aquanode volume, ready to attach to a pod
- **`aq start` / `aq stop` / `aq move`**: bring a pod up on any matching GPU, save its environment and volume and release the box, or move a running pod to a different GPU. `start`, `move` and `aq pods create` skip Spot unless you pass `--spot`, and try AWS on-demand only with `--provider aws` (AWS tells us whether a machine is free only when we try to rent it)
- **`aq env` / `aq volume`**: keep or share an environment version; list, duplicate, restore, or delete a volume's history
- **`aq ssh [name]`** — get a shell on a box: managed keypair, managed `~/.ssh/config` alias, zero setup
- **`aq status <name|id>`** — check a deployment's status, provisioning state, HTTPS URL, and credentials
- **`aq down <name|id>`**: tear down a deployment outright, nothing saved
- **`aq logout` / `aq whoami`** — manage authentication state
- **`aq accounts add|ls|rm <provider>` / `aq connect`** — Aquanode Run on your own provider accounts: keys stay in a 0600 file on this machine, `aq connect` runs the local executor that uses them (Ctrl-C ends it). A create with no connector online exits 11, and one whose provider account could not be read exits 15 (could not look, never "no capacity")

## Install

```sh
curl -fsSL https://github.com/Aquanodeio/aq-releases/releases/latest/download/install.sh | sh
```

This downloads the right binary for your OS/arch from the latest
[GitHub Release](https://github.com/Aquanodeio/aq-releases/releases), verifies its
SHA-256 checksum, and installs `aq` to `/usr/local/bin` (or `~/.local/bin` if
that isn't writable). Then:

```sh
aq version   # confirm the install
aq gpus      # browse live GPU offers across every provider (no account needed)
aq signup    # new here: create an account from the terminal
aq login     # have an account: pair the CLI to it
```

Overrides: `AQ_VERSION` pins a release tag, `AQ_BIN_DIR` sets the install dir.

Or, with a Go toolchain (1.26+):

```sh
go install github.com/Aquanodeio/aq@latest
```

## Use it from an AI coding agent

An agent with `aq` installed can do the whole loop itself: `aq help` opens with a
"Start here" that covers sign-up, paying, running and stopping.

```sh
aq signup --email you@example.com --run   # emails a 6-digit code
aq signup --code 123456                   # creates the account and logs the CLI in
```

You still give it the code, type your own provider keys and open the payment
link yourself.

This repo also ships a short agent skill,
[`aquanode-gpu-jobs`](skills/aquanode-gpu-jobs/SKILL.md), so the agent knows `aq`
exists and asks you before it spends anything.

Claude Code:

```
/plugin marketplace add Aquanodeio/aq
/plugin install aquanode@aquanode
```

Codex, Cursor, Gemini CLI, GitHub Copilot and other agents that read skills:

```sh
npx skills add Aquanodeio/aq
```

Then ask for what you want, e.g. "fine-tune this on my own cloud account and bring back the adapter".

## Quickstart — the one-command deploy

```sh
aq gpus                           # browse live GPU offers (no account needed)
aq signup                         # create an account (or `aq login` if you have one)

# Aquanode Create: ComfyUI on Create credits
aq credits buy 10                 # prints a payment link
aq up --comfyui --name my-box     # rent a GPU, provision it, bring up a working env

# Aquanode Run: your own cloud account. Add its key, then run the local executor:
aq accounts add <provider>        # store that provider's key (keys stay on this machine)
aq up --comfyui --name my-box     # rent through your own provider account

# Narrow what gets rented:
aq up --region eu-west-1          # only this region, as the provider's own code
aq up --spot --retry-until-up     # only Spot: cheaper, can be taken back at any time
aq up --allow-spot --retry-until-up  # Spot first, then on-demand, until one is granted

# → HTTPS URL printed when it's ready
aq ssh my-box                     # get a shell on it
aq down my-box                    # tear it down and stop billing
```

`aq` does the renting and provisioning; snapshot/restore is a durable, standalone
capability of the box itself, so your data outlives any single `aq` session.

## What's running

```sh
aq ls              # live boxes: id, name, status, GPU, provider, hourly rate, age
aq ls --all        # include closed and failed ones
aq ls --json       # the same rows as JSON; `aq status <name> --json` prints one
```

The rate column always names its currency (`0.1500 USD`). That is the provider's
own denomination — not always dollars — so it is never printed as a bare `$`.

## Multiple GPUs

```sh
aq up --gpus 4                  # only consider offers with at least 4 GPUs
aq deploy --snapshot ext-42 --gpus 2
```

Default is 1, max is 8. CPU, RAM and storage scale with the count.

Worth knowing: on providers that sell whole nodes, you get the whole physical box
whatever you ask for, and the price is the same — so `--gpus` there is how you
stop paying node price for a box configured with one GPU's worth of CPU and RAM.
On providers that sell per-GPU slices it picks a different box. `--max-price` is
compared against the **whole offer's** price, not the per-GPU price.

## When the GPU you want is sold out

Two requests that live on the Aquanode server, so they keep working while your
laptop sleeps. The server re-checks the market every 30 to 120 seconds.

```sh
aq watch --gpu H100 --max-price 3          # arm a watch: you get an email when a match appears
aq watch --gpu H100 --wait --timeout 25m   # arm it and block on it
aq watch list                              # active watches
aq watch wait 12 --timeout 25m             # reattach to a watch by id
aq watch cancel 12

aq up --retry-until-up --retry-for 25m --gpu H100   # ask every 30s from this terminal
aq up --when-available --gpu H100 --max-price 3   # queue a bare box; it is RENTED when supply appears
aq queue list
aq queue cancel 3
```

- `--gpu` is the model name exactly as `aq gpus` spells it. `aq watch` fixes the
  letter case from the live feed and warns (but still arms) when the name is not
  in it.
- `--gpus N` is matched **exactly**, not "at least": a 2-GPU offer does not
  satisfy a watch for 1.
- `--max-price` is the **whole offer's** hourly price, not per-GPU. On
  `--when-available` it is required: the box is rented with nobody watching, so
  the ceiling is a mandatory spend rail. A queued box is a bare box with idle
  auto-stop off, so `--comfyui`, `--jupyter`, `--auto-stop`, `--warn-after`,
  `--stop-after`, `--show-secrets`, `--spot`, `--region` and `host:` targets are
  refused. `--name` is allowed.
- `aq up --when-available` goes through the same production guard as any `aq up`:
  from a script or agent it needs `--prod` (or `AQ_ALLOW_PROD=1`).
- `aq up --retry-until-up` is the in-terminal alternative: when the server
  refuses with a plain 409 (no offer matches), it asks again every 30 seconds
  until a box is up or you press Ctrl-C, whatever the provider. It prints a line
  on the first refusal and then one every 10 minutes. `--retry-for 25m` bounds it
  and ends with a line saying `no offer matches`, with nothing rented. A 402 or a
  refusal that carries a code stops at once. Every try uses one deployment name
  (`--name`, else one `aq` makes up): if a request gets no clear answer, `aq` looks
  for that name for at least a minute, follows the deployment if it is there, and
  only then tries again. It cannot be combined with `--when-available`. It stops while the machine
  sleeps; use `--when-available` for a request that outlives the terminal.
- With `--spot` or `--allow-spot`, `--retry-until-up` also waits through a Spot
  refusal. On-demand is asked every 30 seconds and Spot every 2 minutes
  (`--spot-every`, minimum 30s), because each refused Spot try leaves a failed
  deployment in your list. Without `--region`, each Spot try asks the next region
  that has a match, best availability first, then goes around again; a region your
  quota blocks is left out. Otherwise a quota, a missing permission or a missing Spot role
  ends that market only, and the run stops when both are out. Only one request is
  ever open: if a deployment fails without a known reason, `aq` stops and names it
  rather than risk a second box. The last line says which market it rented and the
  hourly price.
- Waiting polls the one watch row every 15 seconds. A network error or 5xx does
  not end the wait; a 401, 403 or 404 does. Ctrl-C leaves the watch armed.

Exit codes for `aq watch --wait` and `aq watch wait`: **0** matched, **13** the
watch ended with no match (expired or cancelled), **14** `--timeout` elapsed and
the watch is still armed (run `aq watch wait <id>` to pick it up; this is not a
failure). With `--json`, stdout is exactly one JSON object, the watch row.

## Run your code as a job

`aq run` is the front door: point at code, get results on the cheapest fitting GPU.
It packs the current folder (respecting `.gitignore` and `.aqignore`, refusing
secret-looking filenames), uploads it, creates a job, streams the build and run
log, and downloads the outputs. A run takes minutes: the box boots, your
dependencies build or restore from cache, then your command runs.

```sh
aq run -- python train.py             # this folder, cheapest fitting GPU
aq run --gpu 24GB -- python train.py  # any GPU model carrying exactly 24GB
aq run --gpu RTX4090 -- python x.py   # or an exact model name
aq run --git https://github.com/me/proj --ref main -- python train.py
aq run --out results/ -- python x.py  # outputs land in ./aq-out/<runId> by default
```

Secret-looking files (`.env`, private keys, `*.pem`) are refused by name; pass
`--include-secret-files` to send them anyway. A folder packing over the 2 GiB
upload limit is refused. Ctrl-C detaches your terminal from the log stream; the
run itself keeps going (check `aq job ls`). Outputs of a succeeded run are
downloaded into `--out` automatically.

`aq job run` takes the same sources with more control: `--git <url> [--ref]`,
`--upload <dir>`, `--notebook <path>` (a source-relative path, run headless),
alongside the existing `--gpu-model`/`--secret`/`--detach` flags. `aq run`
accepts `--secret <name>` too — repeatable, the same team secrets `aq job
run` injects — which is how a private `--git` repo names its credential.

## Run on a box you already rent

`aq push` sends your working directory up; `aq exec` sends it and then runs
something in it, with your terminal attached:

```sh
aq push                                # current directory -> /workspace on your only live box
aq exec -- python train.py             # push, then run it there (Ctrl-C reaches the process)
aq exec my-box -- python train.py      # pick the box by name or id
aq exec --no-push -- nvidia-smi        # skip the upload, just run
```

Edit locally, `aq exec` again — that's the loop. Nothing to install on the box, and it
uses the same SSH alias described below, so `scp`/`rsync`/VSCode keep working alongside it.

| Flag | Meaning |
|---|---|
| `--from <dir>` | Directory to send (default: the current one) |
| `--to <dir>` | Where it lands on the box (default: `/workspace`, must be absolute) |
| `--exclude <pat>` | Skip matching paths — repeatable |
| `--no-default-excludes` | Send `.git`, `node_modules`, `__pycache__` and friends too |
| `--delete` | Make the box mirror your local tree, removing what you deleted |
| `--print` | Print the transfer command instead of running it |
| `--dir <dir>` | *(exec)* Directory to run in — defaults to where the push landed |
| `--no-push` | *(exec)* Don't send anything first |

Add a `.aqignore` next to your code — one pattern per line, `#` for comments — for
excludes you want every push to apply. Datasets and checkpoints belong there; pushing
them over ssh is slower than fetching them on the box.

By default `aq` skips version-control metadata, virtualenvs, module trees and
interpreter caches, which is what keeps a first push seconds rather than minutes.

### Long runs

`aq exec` holds your terminal, so closing the laptop kills the run. For anything
long, detach it:

```sh
aq exec --detach -- python train.py   # prints a run id and returns
aq logs -f                            # follow the newest run
aq logs --list                        # every run on this box, state, command
aq logs --run 20260826-141230 -n 500  # a specific one
```

A detached run keeps going after you disconnect, writes its output to a file on
the box, and records its exit code — so a log that stops moving tells you whether
it finished, crashed, or is just quiet. The run id goes to stdout on its own, so
`RUN=$(aq exec --detach -- python train.py)` works.

**Transport.** If both your machine and the box have `rsync`, `aq` uses it and only
changed files move. Otherwise it falls back to tar over ssh, which re-sends the whole
tree — several provider images ship without `rsync`. `aq` prints which one it used, so
a slow push is never a mystery. `--delete` needs `rsync` and fails loudly without it
rather than silently leaving deleted files on the box.


## SSH

`aq ssh` is the whole connect story — no key to create, no IP to copy, no id to remember:

```sh
aq ssh                            # your only live box — just connects
aq ssh my-box                     # by the --name you gave it (or by numeric id)
aq ssh my-box -- nvidia-smi       # run one command instead of opening a shell
aq ssh my-box -L 8888:localhost:8888   # forward a port
aq ssh my-box --print             # print the ssh command instead of running it
```

**The alias is the point.** `aq` maintains `~/.ssh/aquanode.config` — one `aq-<name>`
Host block per live box — and adds a single `Include` line to your own `~/.ssh/config`.
So everything that speaks `ssh_config` works with no `aq` involved:

```sh
ssh aq-my-box
scp big.safetensors aq-my-box:/workspace/
rsync -av ./data/ aq-my-box:/workspace/data/
code --remote ssh-remote+aq-my-box /workspace
```

What `aq` touches, and why:

| Path | Owner | Notes |
|---|---|---|
| `~/.ssh/aquanode_ed25519[.pub]` | `aq` | Generated on first use **only if** you have no usable key. An existing `~/.ssh/id_ed25519` is preferred so your setup stays un-fragmented; `AQ_SSH_KEY` overrides both. |
| `~/.ssh/aquanode.config` | `aq` | Regenerated wholesale from your live deployments on every `aq ssh` / `up` / `down`. Don't edit it. |
| `~/.ssh/aquanode_known_hosts` | `aq` | Aquanode boxes only, so a recycled provider IP can never trigger a host-key warning against *your* infrastructure. |
| `~/.ssh/config` | **you** | `aq` adds exactly three lines, once, between `# BEGIN aquanode` / `# END aquanode` markers. Everything outside them is left byte for byte. Delete the block to opt out. |

Two details worth knowing. The `Include` goes at the **top** of your config because
`ssh_config` is first-match-wins per keyword — appended blocks lose to any earlier
`Host *` stanza you already have. And because the platform does not publish box host
keys, the generated stanzas use a dedicated known_hosts with
`StrictHostKeyChecking accept-new`: no prompt on first connect, but a *changed* key on
a later connect still fails loudly. Keys are kept per deployment (`HostKeyAlias`), not
per address, so a new box on an address an old one had is not refused.

## Build from source

```sh
go build ./...
go test ./...
```

Releases are cut by pushing a `v*` tag — `.github/workflows/release.yml` runs
[GoReleaser](https://goreleaser.com) (`.goreleaser.yml`) to build the
linux/darwin × amd64/arm64 binaries and publish the Release.

## Our promise — no rug-pull

- **`aq` stays Apache-2.0.** We won't relicense already-released code out from
  under you, and we won't move the CLI behind a paywall. The `LICENSE` file ships
  inside every release tarball alongside the binary.
- **BYO-bucket is forever.** Snapshots taken via this flow go to a bucket *you* own;
  any hosted convenience is strictly additive and opt-in.

If we ever add paid services, they sit *on top of* these commitments, not in place of
them.

## Contributing

Contributions welcome — by **DCO sign-off, not a CLA**. Add a `Signed-off-by` line to each
commit (`git commit -s`) to certify you wrote the change and can submit it under the
project license. See **[CONTRIBUTING.md](CONTRIBUTING.md)** and the **[DCO](DCO)**.

## License

[Apache-2.0](LICENSE) © Aquanode and the aq contributors.
