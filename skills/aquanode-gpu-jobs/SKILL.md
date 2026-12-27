---
name: aquanode-gpu-jobs
description: Run your code on a GPU from your own cloud accounts with Aquanode's `aq` CLI and bring the results back, or start a ComfyUI machine. Use when the user wants to run something on a GPU they do not have locally, for example fine-tuning or training a model, batch inference, transcription, embeddings, evals, benchmarks, rendering or ComfyUI.
license: Apache-2.0
---

# Run something on a cloud GPU with `aq`

The CLI documents itself. Install it, then read its help and follow that: it is
always right for the version installed, and this file only points at it.

```bash
aq version || curl -fsSL https://github.com/Aquanodeio/aq-releases/releases/latest/download/install.sh | sh
aq signup -h >/dev/null 2>&1 || echo "aq is missing or too old: run the install command above"
aq help      # "Start here" covers sign-up, paying, running and stopping
aq whoami    # already logged in?
```

The installer puts `aq` in `/usr/local/bin`, or `~/.local/bin` when that is not
writable, so that directory must be on `PATH`.

## Rules

1. **Renting a GPU spends the user's money.** Before you start anything, tell
   them the GPU, the hourly price (`aq gpus`) and your estimate of the total,
   and wait for a yes. A budget they already gave you for this counts as the yes.
2. **Ask before creating an account.** `aq signup` emails the user a code; ask
   them for it. Ask whether they want Aquanode Run (their own cloud accounts) or
   Aquanode Create (ComfyUI on credits). With an account already, use `aq login`.
3. **Never handle keys or cards.** The user runs `aq keys add <provider>` and
   `aq secret set <name>` in their own terminal, and pays on the page that
   `aq credits buy <pack>` links to.
4. **Do not leave a machine running.** Check with `aq ls` and `aq job ls`, and
   stop what is finished or unwanted with `aq down` or `aq job cancel`.
5. `aq run` and `aq job run` follow the log until the run ends. If your shell
   tool has a time limit, use `aq job run --detach`, then `aq job ls`,
   `aq job logs <job>` and `aq job pull <job>`.
