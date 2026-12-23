# Troubleshooting

> **Optional support material.** A healthy install-and-run path never needs this
> document — the [README](../README.md) gets you from install to a working sandbox
> without it. This file is a problem -> fix reference for when bubble stops you with an
> error, keyed to the tool's **real, greppable error strings** so you can match what
> you see on screen against an entry here.

## The `bubble: error:` prefix convention

Every user-facing error bubble prints starts with the literal prefix `bubble: error:`
(for example the preflight, export-guard, and stale-bridge messages below all begin
with it). If a message on your terminal starts with `bubble: error:`, it came from
bubble intentionally — copy the distinctive part of the line and `grep` for it in this
document or in the source to find the exact cause.

## Preflight failures

Before running, bubble checks that Lima is installed and new enough
(`internal/preflight/preflight.go`, `internal/preflight/version.go`). There are two
preflight failures you might hit.

### `limactl` not found

If `limactl` is not on your `PATH`, bubble refuses to run with this exact message:

```
bubble: error: limactl not found — install Lima with `brew install lima`
```

**Fix:** install Lima.

```
brew install lima
```

(`brew install lima` is a real, published dependency — install Lima itself with
Homebrew. Note that bubble the tool is **not** on Homebrew yet; you build bubble from
source per the README.)

### Lima too old

bubble requires **Lima >= 0.21.0** (`minLimaVersion = {0, 21, 0}` in
`internal/preflight/version.go`). If your installed `limactl` is older, bubble refuses
to run with this exact message (the `X` is your actual detected version):

```
bubble: error: limactl X found, but bubble requires >= 0.21.0 — upgrade with `brew upgrade lima`
```

**Fix:** upgrade Lima.

```
brew upgrade lima
```

## Gatekeeper: "cannot be opened" / unsigned binary

The v1 bubble binary is **unsigned**, so macOS Gatekeeper may quarantine it and refuse
to run it — you will see a system dialog saying the binary "cannot be opened because it
is from an unidentified developer" (or that it cannot be opened at all), rather than a
`bubble: error:` line, because Gatekeeper blocks the process before bubble runs.

**Fix:** clear the quarantine attribute on the binary you built:

```
xattr -d com.apple.quarantine ./bin/bubble
```

> **Caution:** this removes the macOS quarantine flag, telling Gatekeeper to trust the
> binary. Only run it on a binary you built yourself from this source tree. (A signed,
> Homebrew-distributed binary is planned but not shipped yet — until then, this is the
> expected first-run step.)

## `bubble export` refuses: sandbox HEAD has diverged from host HEAD

`bubble export` compares the sandbox's git `HEAD` against your host's
`git rev-parse HEAD`. If the host has moved on since the sandbox was populated (you
committed, rebased, or checked out a different commit on the host after entering the
sandbox), export refuses rather than produce a patch against the wrong base. The exact
message (`internal/vm/export.go`) is:

```
bubble: error: sandbox HEAD has diverged from host HEAD (<host-head>) — either the host has
moved on since this sandbox was populated, or the sandbox's own history was rewritten in
place by a rebase or an amend. Check out the matching commit on the host before retrying,
or run `bubble reset` to re-import the host project onto the host's current HEAD (WARNING: reset discards
everything in the sandbox workspace that is not in the host project, including commits and
changes made only inside the sandbox — export what you can first if unsure): ...
```

**What it means:** your host's current commit no longer matches the commit the sandbox
was built against, so the diff bubble would compute is not meaningful.

**Fix — two options, as the message states:**

1. **Check out the matching commit on the host**, then retry `bubble export`; or
2. **Run `bubble reset`** to re-import the host project.

> **Warning (from the message itself):** `bubble reset` **discards any
> commits or changes made only inside the sandbox.** If you might have unexported work
> in the sandbox, export what you can *first* (option 1 above, or export against the
> old base) before you reset.

Related guard: `export` also requires an existing sandbox — if none exists yet, it tells
you to run `bubble shell` first.

## `bubble compose up` refuses: the compose file differs

```
bubble: error: compose.yaml differs between the host project and the sandbox workspace (...)
```

**What it means:** the stack runs the copy in the sandbox workspace, which persists between
sessions, and bubble only starts it if it matches yours. One of the two was edited.

**Fix:** make the same edit inside `bubble shell`, bring the sandbox's version out with
`bubble export`, or run `bubble reset`.

## `bubble compose up` refuses: the file cannot run in the sandbox

```
bubble: error: this compose file cannot run in the sandbox (...). Fix these before retrying:
```

**What it means:** the file uses a setting that could reach outside the sandbox, or that a
file written by the agent could change. Each line names the service and the setting.

**Fix:** change the listed settings. See
[what a compose file can use](compose-networking.md#what-a-compose-file-can-use).

## `bubble compose up` reports services outside gVisor

```
bubble: error: these compose services are running outside gVisor: ...
```

**What it means:** some of the stack's containers were started without gVisor, usually by an
older bubble.

**Fix:** run `bubble compose down`, then `bubble compose up`. Named volumes are kept.

## `bubble reset` refuses

```
bubble: error: refusing to reset the sandbox workspace while ...
```

**Fix:** the message names what is still using the workspace. Exit the live session, run
`bubble compose down`, or let the export finish, then run `bubble reset` again.

If it names a session container but no `bubble shell` or `bubble run` for this directory is
open, the container was left by one that did not end cleanly, for example after bubble was
killed with `kill -9`. The message gives the command that removes it.

## A command refuses to copy the project in again

```
bubble: error: no completed copy is recorded for this sandbox's workspace (it was created by
an older bubble, or the last copy was interrupted), and copying the host project in again
would overwrite ...
```

**What it means:** the next entry has to copy the host project in once more, but a session,
compose stack or export for this project is still using the workspace.

**Fix:** follow the end of the message: exit the session, run `bubble compose down`, or let
the export finish. Then run the command again.

## A copy stops: files on the host changed

```
bubble: error: files on the host changed while bubble copied them, twice in a row: "dist/app.js".
Stop whatever is writing them and run the command again
```

**What it means:** something on the host, such as a build, a watcher or an editor, kept writing
files in the project while bubble copied it in. bubble copies once more when that happens, and
stops after the second time so that the sandbox does not start from a half-written project.

**Fix:** stop the program that writes the named files, or add them to `.bubbleignore` if the
sandbox does not need them. Then run the command again.

## Stale-bridge error on shared-VM compose

After a previous `bubble compose down`, a leftover CNI bridge can block recreating the
project network the next time you run `bubble compose up`. bubble detects this and gives
you **context-aware** remediation — the fix differs between shared and per-project mode
(`internal/vm/compose.go`). See [compose-networking.md](compose-networking.md) for the
full explanation; the recovery steps are:

**Shared-bound project** — do not destroy the shared VM; remove just this project's
network or bring its stack down. The exact message is:

```
bubble: error: the project network could not be recreated after a previous down left a
stale bridge — run 'bubble compose down' for this project (or 'sudo nerdctl network rm
<proj>_default' inside the shared VM bubble-shared) and retry; leave the shared VM
itself running
```

**Fix:** run `bubble compose down` for this project, **or** remove just its network
inside the shared VM:

```
sudo nerdctl network rm <proj>_default
```

> **What this removes:** `nerdctl network rm <proj>_default` deletes **only this
> project's** CNI network inside the shared VM. It does not touch sibling stacks or the
> shared VM itself — that is exactly why the shared-mode message tells you to leave the
> shared VM running. Then retry `bubble compose up`.

**Per-project project** — here it is safe to clear the whole sandbox. The exact message
is:

```
bubble: error: the project network could not be recreated after a previous down left a
stale bridge — run 'bubble destroy' to clear it, then retry
```

**Fix:** run `bubble destroy`, then retry `bubble compose up`.

```
bubble destroy
```

> **What this removes:** `bubble destroy` removes this project's per-project sandbox and
> all its changes, plus its state under `~/.config/bubble` — `sandboxes/<name>/` and
> `output/<name>/` (which holds `changes.patch`). Only reach for it when you are done
> with the sandbox's current state; apply or copy any export you want to keep first.

## When in doubt

- Every bubble error starts with `bubble: error:` — match the line here or `grep` the
  source for it.
- `bubble status` and `bubble ls` are read-only and safe to run at any time to inspect
  what state your VMs and stacks are in (see the [README's command reference](../README.md#command-reference)).

---

*For the runtime model behind these errors, see [architecture.md](architecture.md); for
the compose/network internals, see [compose-networking.md](compose-networking.md).*
