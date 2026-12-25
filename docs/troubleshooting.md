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

(`brew install rawmind/tap/bubble` installs Lima along with bubble.)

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
> binary. Only run it on a binary you built yourself from this source tree. A bubble
> installed with Homebrew is built on your Mac and is not quarantined.

## `bubble export` refuses: no record of what was copied

```
bubble: error: bubble has no record of what was copied into this sandbox, so it cannot tell
the agent's changes from yours ...
```

**What it means:** the sandbox was set up by bubble 0.3.x or older, which kept no copy
record, or the record was removed. bubble never rebuilds a record from the host as it is
now, because that would mix your host changes into the agent's.

**Fix:** if the sandbox holds work you want, export it with the bubble version you used
before and apply or keep the patch. Then run `bubble reset`, which copies the project in
again with a record (`bubble reset --repo <name>` for a writable added repo). **Reset
discards every sandbox change you have not exported.**

Related guard: `export` also needs an existing sandbox. If none exists yet, it tells you to
run `bubble shell` first.

## `bubble export` refuses: the copy record is there, but bubble could not check it

bubble uses the git on your Mac to read its copy record. If that git stops working, for
example because a macOS update removed the Command Line Tools, every export stops. The
record and the work in the sandbox are untouched.

**Fix:** run `git --version` on the Mac. If it fails, repair git (`xcode-select --install`
for Apple's git), then export again. **Do not run `bubble reset`**: it discards the work in
the sandbox and does not repair git.

## `bubble export` refuses: the copy record is damaged

The record is there, but its files on the Mac are damaged, missing or unreadable. The work in
the sandbox is untouched, but bubble can no longer tell it from what was copied in.

**Fix:** if you have a backup of `~/.config/bubble/sandboxes/<name>/base`, or its permissions
changed, restore it and export again. Otherwise copy the work you need out of the sandbox by
hand first. Only then run `bubble reset`, which copies the project in again with a new record.
**Reset discards everything in the sandbox.**

If the message says a newer bubble wrote the record, nothing is damaged: export with that
version of bubble.

## `bubble export` refuses: the last apply did not finish

An `--apply` that failed part way, or was cut short, leaves a marker. Every export refuses
until you settle it, because bubble cannot know which files on the host hold the new
version. The failure message lists, per file, whether the host holds the old or the new
version.

**Fix:** finish the apply by hand (the patch path is in the message) and run
`bubble export --pending=applied`, or undo what it changed (`git apply -R <patch>` where it
applies) and run `bubble export --pending=dropped`. `applied` is refused, with the names of
the files, while the host still lacks part of the patch. With several repos, add
`--repo <name>`. A `bubble reset` also clears the marker, and says where the patch was.

## `bubble export --apply` stops: files git cannot bring back

```
bubble: error: nothing was applied, because the patch deletes files that git cannot bring
back on the host ...
```

The patch deletes files that are untracked on the host, or that have changes you have not
committed, so git could not restore them. Each one is named with its state.

**Fix:** write the patch with `bubble export -o <file>` and review it, commit or move the
files you want to keep, or run `bubble export --apply --allow-delete` to apply anyway.

## `bubble export` stops: files kept changing

bubble reads the sandbox while the agent may still be writing. If the files it lists change
before it has read them, it reads everything once more; if they change again, it stops
and writes nothing. Wait until the agent is idle, then export again. The message names the
last file that moved. If nothing is writing that file, check that the sandbox user can read
it.

## `bubble export` stops: the sandbox user cannot read a file

A new or changed file has permissions that keep the sandbox user from reading it, or root
owns it. bubble names such files and writes nothing, so that the patch never silently
leaves out work.

**Fix:** in the sandbox, run `chmod u+r <file>`, then export again. A new file you do not need
can also be deleted or added to `.gitignore`. That does not work for a file that was copied
in: `.gitignore` has no effect on it, and deleting it puts the deletion in the patch. If root
owns a file of the project, starting `bubble shell` gives it back to the sandbox user. It
does not do that for repos added to the project.

## `bubble export` refuses: the patch cannot be applied safely

The patch would add a file where the host has a file or folder that was never copied in.
The message names the path. There are six causes, with different fixes:

- **You applied the last patch by hand.** Run `bubble export --pending=applied`, then export
  again. This also works if the agent has worked on since. `bubble export --apply` avoids
  the extra step.
- **You edited a file after applying the patch by hand, or applied an older patch.** bubble
  cannot tell your version from the agent's, so it names the file and does not record it.
  Move your version aside, put back the file as it was before the patch (for a new file,
  nothing), run `bubble export --apply`, then merge your version in.
- **You made a file of that name on the host yourself.** Move or rename one of the two, then
  export again. Or bring the two in line with `bubble run --sync` or `bubble reset`. **Both
  copy the host in again and discard every sandbox change that is not on the host**, so
  first make sure the host has everything you want from the sandbox.
- **The name is one `.bubbleignore` hides, or differs from a host file only in letter
  case.** Rename or remove it in the sandbox, then export again.
- **The sandbox holds two names that are the same file on the Mac** (`README.md` and
  `readme.md`). Rename or remove one of them in the sandbox, then export again.
- **The agent replaced a folder with a file or a symlink, and that folder on the host still
  holds a folder with no files in it.** Git cannot delete it as part of a patch. Delete the
  folder the message names, with any empty folders in it, then export again.

## `bubble export --apply` refuses: the patch changes `.bubbleignore`

`.bubbleignore` decides which host files are copied into the sandbox. A patch from the
sandbox that adds, changes or deletes it could uncover files you hid, on the next copy.
Every export warns about such a patch, and `--apply` does not apply it.

**Fix:** write the patch with `bubble export -o <file>`, read what it does to
`.bubbleignore`, apply it yourself with `git apply <file>`, then run
`bubble export --pending=applied`.

## `bubble export --apply` refuses: the last patch is not recorded

You applied the last patch by hand, and bubble does not know that yet. A plain export warns
about the same thing and still writes the patch, but that patch may not apply.

**Fix:** run `bubble export --pending=applied`, then export again.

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
