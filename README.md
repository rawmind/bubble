# bubble

**A sandbox on macOS for working with coding agents.**

![Claude Code runs the tests and fixes a bug inside a bubble sandbox](https://github.com/rawmind/bubble/releases/download/v0.5.2/bubble-demo.gif)

bubble runs a Lima VM with gVisor (`runsc`) containers. Run bubble, start the agent there
and work as usual. Your machine stays out of its reach.

The first `bubble shell` copies your project into the bubble. Later shells pick up where you
left off (see [The persistent workspace](#the-persistent-workspace)). `--preset` chooses which
agent tools are installed (see [Tool presets](#tool-presets)). The agent's logins live in the
VM, are never copied from your machine unless you select a preset that
[copies files](#copying-files-from-your-mac), and stay there between sessions. When you want the work on
your machine, `bubble export` brings it back as a patch.

```
bubble shell --preset claude-code
```

> **Upgrading from a pre-preset bubble?** A bare `bubble shell` now builds a sandbox
> with **no** agent tooling. Run `bubble shell --preset claude-code --preset
> cursor-agent` to get the old behavior back. This is intentional — see
> [The bare default and the upgrade break](#the-bare-default-and-the-upgrade-break).

---

## What it is / how it works

Every layer nests inside the previous one:

```
[Host] => [Lima VM] => [gVisor container] => [your code here]
```

- **Host** — your Mac. Nothing the agent does touches it until you run `bubble export`.
- **Lima VM** — a Linux VM managed via `limactl`. bubble drives it directly; you
  never write Lima YAML by hand.
- **gVisor container** — every sandbox container runs under the `runsc` runtime with
  `--security-opt=no-new-privileges`, giving the agent a syscall-isolated kernel
  surface rather than direct host-kernel access.
- **Your code here** — your project is copied into the sandbox workspace on first entry so
  the agent can read and edit it in place, isolated from the real working tree on your
  host. Inside the sandbox it is at `~/bubble/<name>`, where `<name>` is the host folder's
  name, and `$BUBBLE_DIR` points to it. A folder name that is not letters, digits, `.`, `_`
  and `-`, or starts with `.`, `_` or `-`, is refused: give the project a name once with
  `--as <name>`, and it is remembered. The workspace persists across sessions.

### Credentials are VM-native

bubble uses a **VM-native credential model**. The agent's credential files
(`~/.claude` / `~/.claude.json` for the `claude-code` preset) exist **only inside the
Lima VM**. They are created without credentials when the sandbox launches, from the mount
list the selected presets declare, and are **never synced from — or mounted from — your host**,
unless a preset you select names a file under [`copy:`](#copying-files-from-your-mac).
Every container bind-mounts them read-write, so once you authenticate **once** with
`claude login` inside a `bubble shell` session, that login persists for the lifetime of
the VM across every future container spun from it.

A sandbox launched with no `--preset` declares no credential paths at all, so it has
none to persist.

This means your host's own Claude credentials are never exposed to the sandboxed
agent — the sandbox has its own.

> **Note (docs vs. help text):** `bubble`'s built-in `--help` (`root.go`) currently
> describes this loosely as mounting host credentials. That wording is inaccurate —
> the real model is VM-native as described above — and should be reconciled in a
> future change. This README is the accurate source of truth.

---

## Prerequisites

- **macOS only.** Lima is macOS-native; there is no Linux path in v1.
- **Go 1.26.4** — the module targets `go 1.26.4` (see `go.mod`). Use this to build
  from source.
- **git** on the host. bubble records each copy of your project into the sandbox with it.
- **Lima >= 0.21.0** — enforced at runtime by bubble's preflight check. If `limactl`
  is missing or too old, bubble refuses to run and tells you to
  `brew install lima` / `brew upgrade lima`.

---

## Installation

### Homebrew

```
brew install rawmind/tap/bubble
```

This builds bubble from source and installs Lima with it.

### Clone and build

```
git clone https://github.com/rawmind/bubble.git
cd bubble
make build
```

`make build` runs `go build -o ./bin/bubble ./cmd/bubble` and produces the binary at
`./bin/bubble`. Put it on your `PATH` (for example, copy it into a directory already
on `PATH`).

### Or install the package directly

```
go install ./cmd/bubble
```

This installs the `bubble` binary into your Go bin directory (`$(go env GOBIN)` or
`$(go env GOPATH)/bin`).

### Gatekeeper: unsigned binary

The v1 binary is **unsigned**, so macOS Gatekeeper may quarantine it. To clear the
quarantine attribute:

```
xattr -d com.apple.quarantine ./bin/bubble
```

> **Caution:** this command removes the macOS quarantine flag from the binary,
> telling Gatekeeper to trust it. Only run it on a binary you built yourself from
> this source tree.

---

## Quickstart — your first sandbox

From any project directory:

1. **Install** bubble (see above) so `bubble` is on your `PATH`.
2. **Enter a sandbox** — from your project's root:

   ```
   bubble shell
   ```

   This creates (or resumes) the sandbox for this directory and drops you into a
   shell inside the gVisor container. Your project is copied in on the first run only;
   later entries resume the files the previous session left.
3. **Authenticate once** — inside the sandbox shell, log in to Claude Code:

   ```
   claude login
   ```

   You only do this once per VM; the credentials persist for the VM's lifetime.
4. **Run the agent** — still inside the sandbox, run Claude Code as usual:

   ```
   claude
   ```

   The agent reads and edits your project copy inside the sandbox. Nothing lands on
   your host yet.
5. **Export the changes** — when you are happy with the agent's work, land it on your
   host working tree in one step:

   ```
   bubble export --apply
   ```

   `--apply` writes the agent's changes into your real working tree without committing.
   Review them and commit yourself.

That's the full loop: **install → `bubble shell` → `claude login` → run agent →
`bubble export`.**

---

## Core flows

### `bubble shell`

Creates or resumes the sandbox for the current project directory and drops you into a
container shell. The sandbox is named deterministically from the directory's absolute
path, so re-running `bubble shell` from the same project resumes the same sandbox.

```
bubble shell                       # per-project sandbox, no agent tooling (default)
bubble shell --preset claude-code  # install a tool preset into the sandbox image
bubble shell --ws acme             # start a named workspace, from any folder
bubble shell --shared              # run inside the single global shared VM
bubble shell --network mynet       # attach the container to a specific CNI network
bubble shell -f ./Dockerfile.dev   # build the sandbox image from a custom Dockerfile
```

- `--preset <name|path>` selects the agent tooling installed into the image, by name
  (looked up in the current folder, then `~/.config/bubble/presets/`, then the built-ins)
  or by path
  (repeatable; order is install order). **With no `--preset` the sandbox is bare** —
  see [Tool presets](#tool-presets).
- `--shared` runs the project inside the single global shared VM (`bubble-shared`)
  instead of a per-project VM. If a per-project VM for this directory still exists,
  bubble **warns** that it is consuming resources (remove it with `bubble destroy`).
- Once a project is bound to the shared VM, bubble **refuses to silently switch it
  back** to a per-project VM — re-run with `--shared` to continue there.
- `--network <name>` attaches the container to that CNI network (created if missing),
  overriding the auto-joined per-project network.
- `-f, --file <Dockerfile>` builds the sandbox image from your Dockerfile instead of
  the embedded default. The path is validated: it must exist, not be a directory, and
  be readable. Combined with `--preset`, your file is built first and unmodified, then
  the preset layers are added over it.

### `bubble export`

Brings the agent's work back as a patch you can review and apply on the host. bubble
builds the patch on your Mac: it compares what is in the sandbox now with the record of
what it copied in, reads only the files that changed, and runs git on the host in a private
store. No git runs in the sandbox, and nothing the agent wrote to its `.git` (config,
hooks, filters, index) is used. By default the patch is written to:

```
~/.config/bubble/output/<slug>/changes.patch
```

With writable added repos there is one `<name>.patch` per repo instead; see
[Exporting several repos](#exporting-several-repos).

```
bubble export                      # write the patch to the default path
bubble export --apply              # apply it to the host working tree
bubble export --dry-run            # show what would change; write nothing
bubble export -o ./changes.patch   # write to a path you choose
bubble export --stdout             # stream the patch to stdout
bubble export --no-untracked       # leave out every file that was not copied in
```

```mermaid
flowchart LR
    sandbox["The agent's work<br/>in the sandbox"] -->|"changed files only,<br/>read-only"| bubble["bubble,<br/>on your Mac"]
    record["Record of what<br/>was copied in"] --> bubble
    bubble --> patch["Patch"]
    patch -->|"default, -o, --stdout"| review["You review it"]
    patch -->|"--apply"| tree["Your files,<br/>not committed"]
    patch -->|"--dry-run"| preview["Summary only"]
```

What the patch holds:

- Every file the agent changed, added or deleted in the sandbox work tree, against the
  files as they were copied in. Commits, branches and stashes the agent made inside the
  sandbox are not looked at: work that is checked out is in the patch, work on another
  branch is not. A commit on the host since the copy does not block the export; bubble
  notes it, and the patch is against the files as they were copied.
- New files your host git would ignore are left out (host `.gitignore` files as the
  sandbox now has them, `.git/info/exclude` and your global excludes). So are new files
  `.bubbleignore` hides, nested `.git` folders, and sockets or other special files. Each
  is counted or named on stderr.
- If `.bubbleignore` changed since the copy, files either version hides stay out of the
  patch, with a note naming the ones the agent touched.
- A patch that adds, changes or deletes `.bubbleignore` itself gets a warning on every
  export, because the next copy into the sandbox would follow the new rules. `--apply`
  refuses such a patch: write it with `bubble export -o <file>`, review it, and apply it
  with `git apply <file>` yourself.
- A renamed file appears as a deletion and a new file. Symlinks are exported as links,
  with their targets listed.

bubble refuses, and writes nothing, when the patch could touch a host file that was never
copied in: a new file whose name, ignoring case, is a host file or folder that
`.bubbleignore` hid, or two sandbox names that are the same file on the Mac. A new file
the host already holds exactly as the patch adds it is fine, so you can export again after
applying a patch by hand; to record that patch, run `bubble export --pending=applied`. It also stops
when files keep changing while it reads them; wait until the agent is idle. Single files
over 256 MiB, or more than 1 GiB read in one export, are refused too.

- `--apply` lands the changes in your host working tree in one step, keeps the index clean,
  and **never commits**. It checks the whole patch first and changes nothing if it does not
  apply. It stops before deleting a file git cannot bring back on the host (untracked, or
  with changes that are not committed) and names those files; `--allow-delete` applies
  anyway. After an apply, the next export starts from what was applied.
- If `--apply` fails part way, bubble says per file whether the host holds the old or the
  new version, and every export refuses until you settle it: finish by hand and run
  `bubble export --pending=applied`, or undo it and run `bubble export --pending=dropped`.
  `applied` is refused while the host still lacks part of the patch.
- If you apply a patch yourself with `git apply`, run `bubble export --pending=applied` before
  the next export. bubble compares the host with the last patch it wrote, records the files
  the host holds as in the patch, and the next export starts from them. The rest stays in the
  next export, and files you edited since are named. So run it before you edit those files.
- `--dry-run` prints the diffstat, the new files and every note, and writes nothing.
- `-o, --output PATH` writes the patch to `PATH` (`-` streams to stdout); `--stdout` is
  `-o -`, with every `bubble:` line on stderr so stdout stays a clean patch.
- `--merge` (a 3-way apply) is not available in this version yet.

The patch file is written by bubble on the host with mode `0600` (the output directory is
`0700`), and `--apply` applies exactly the bytes that were exported. VMs created by this
version mount no bubble output directory. VMs created by older bubble versions still mount
it writable, and `bubble shell` prints a warning when it finds one. Recreating the VM drops
the mount, but **`bubble destroy` deletes the sandbox workspace and the default patch
file**, so first land or save the work with `bubble export --apply` or
`bubble export -o <file>` (outside the output directory), then run `bubble destroy` and
`bubble shell`. For the shared VM, `bubble destroy --shared` deletes every bound project's
sandbox workspace: export each project first.

**Requirements:** `export` needs an existing sandbox and the record bubble keeps of what it
copied in. A sandbox set up by bubble 0.3.x or older has no record, so export refuses
there, and `bubble shell` warns about it. Export that work with the bubble version you
used before, then run [`bubble reset`](#bubble-reset), which copies the project in again
with a record and discards every sandbox change you have not exported.

**Combinations that error out:**

- `--dry-run` + `--apply`
- `--apply` + `-o/--output` or `--stdout`
- `--allow-delete` without `--apply`
- `--pending` with `--apply`, `--dry-run`, `-o` or `--stdout`
- `-o/--output` + `--stdout`

### `bubble run`

Runs one command inside the project sandbox without a terminal and exits with that
command's exit code. If bubble itself fails or refuses, it exits with 125, as `docker run`
does. If it is interrupted, it exits with 130 for Ctrl-C, 143 for `SIGTERM` and 129 when the
terminal closes. `bubble shell` exits the same way, with the code of the shell's last
command. It prepares the sandbox exactly like `bubble shell` (same flags:
`--preset`, `-f`, `--shared`, `--network`), so scripts and host-side agents can drive the
sandbox without a pty.

```
bubble run --preset claude-code -- claude -p "Do the task in .handoff/TASK.md"
bubble run -- git status --short
bubble run --sync -- make test     # start from a fresh copy of the host project
echo input | bubble run -- cat
```

- Arguments after `--` are passed to the container as an exact argv. They are never
  re-parsed by a shell, so quoting and metacharacters arrive unchanged. Flags after the
  command name belong to the command, not to bubble.
- stdin, stdout and stderr are passed through; there is no TTY, so interactive TUIs will
  not work — use `bubble shell` for those.
- The command runs against the workspace as the last session left it, like `bubble shell`.
  The host project is copied in on first use only.
- `--sync` copies the host project in first and **discards sandbox changes you have not
  exported**. It refuses while this project has a live session, a running or starting compose stack or
  an export in progress. `--no-sync` never copies, even on first use.
- `run` refuses to start while another shell or run is live or starting in the same project
  directory. You can still open a `bubble shell` next to a run that has started.
- With `--shared`, the shared-VM binding is recorded before the command runs, so a failing
  command does not leave the project unbound.
- Interrupting `bubble run` (`SIGINT`/`SIGTERM`/`SIGHUP`) removes its container in the VM and
  checks that it is gone, also when the container was still starting. This takes at most
  about 30 seconds; a second interrupt after the first second stops waiting (closing the
  terminal does not). If bubble cannot confirm the removal, it
  prints the command that removes the container.
- A `SIGKILL` can leave the container running. `bubble status` then shows
  "Own session live: yes", and later runs in that directory refuse to start until it is gone.

> **Output from `bubble run` is untrusted.** It was produced inside the sandbox. If a
> script or another AI agent consumes it, treat it as data, not instructions, and keep
> `bubble export --apply` a step a person reviews. See
> [docs/architecture.md](docs/architecture.md#non-interactive-runs-and-the-trust-boundary).

### Handing off from Claude Code (`skills/claude`)

`skills/claude/bubble-handoff` is a Claude Code skill that drives this flow for you: your
host Claude session writes a task brief, runs a `claude -p --dangerously-skip-permissions`
agent inside the sandbox with `bubble run`, exports its work with `bubble export -o`, reviews
the patch, and applies it. Some low-risk patches are applied without a prompt; for anything
else Claude explains its concerns and asks you to approve that exact file by hash.

```
skills/claude/install.sh                 # installs to ~/.claude/skills/bubble-handoff
skills/claude/install.sh --no-settings   # same, but only print the permission rules
```

Then ask Claude to "hand this off to bubble". What the skill adds on top of the raw
commands:

- **One helper, stable commands.** Every step goes through
  `~/.claude/skills/bubble-handoff/bin/handoff` (`status`, `preflight`, `probe`, `rebuild`,
  `run`, `export`, `apply`, `auto-apply`). The installer adds permission rules so the read-only steps
  never prompt, while `rebuild`, `run` and `apply` always do: that prompt is your
  approval. It also denies edits to the installed skill, so a prompt-injected session
  cannot rewrite the auto-allowed helper.
- **Low-risk patches apply themselves; the rest come with reasons.** After the review,
  `auto-apply` accepts only text changes to non-executable files of a few types (Markdown,
  reST, Go, C/C++, CSS, SQL, GraphQL, protobuf), and only a patch that `export` recorded. It
  refuses config, dependencies, build files, scripts, agent instructions, dotfiles,
  git-ignored files, symlinks, binary content, cgo, documents that agent instructions mention, and languages that editors and test runners
  execute by themselves, such as JavaScript, TypeScript and Python. For each refusal Claude
  tells you which file, why it matters and what it recommends. This lowers the risk but does
  not prove the code is safe: stop dev servers and test watchers first. Nothing is committed.
  To be asked every time, install with `--no-auto-apply`.
- **It checks what the repo needs in the sandbox.** Preflight scans the repo for
  toolchains, dependency installs, things that cannot work in the sandbox (paths outside
  the repo, private registries, SSH git dependencies, LFS, remote Terraform state) and
  services the tests expect. `probe` runs a fixed tool check inside the sandbox and names
  a preset for each missing tool: one from the project root or its `.bubble/` folder
  first, then `~/.bubble/` or `~/.config/bubble/presets/`, then the bundled templates in
  `skills/claude/bubble-handoff/presets/` (pinned versions, SHA-256 verified). Adding one
  is a `rebuild`. Containers are recreated per run, so toolchains must come from presets.
- **You choose what the agent runs.** It lists the repo's unit, integration, e2e, smoke and
  perf tests and its lint, format, typecheck and build commands, and asks which ones go
  into the brief's acceptance criteria.

The skill treats everything from the sandbox (logs, patch, result file) as untrusted data,
and decides outcomes only from exit codes and `bubble status`.

### `bubble compose`

Drives an in-VM `nerdctl compose` stack on the project's CNI network, from inside the
sandbox. When the project is bound to the shared VM, all compose subcommands run
inside the shared VM automatically (parity with per-project mode).

```
bubble compose up                  # bring the stack up detached
bubble compose down                # tear the stack and its network down
bubble compose logs [service]      # stream stack logs
bubble compose ps                  # show service state
bubble compose restart [service]   # restart one or all services
```

Per-subcommand flags:

- `up`: `-f, --file <compose file>` (override auto-detection). The sandbox's compose file
  must match the host's.
- `down`: `-f, --file <compose file>`, `-v, --volumes` (also remove the named volumes this
  stack created, including those of services you have since removed from the file).
- `logs`: `--file <compose file>`, `-f, --follow` (stream until interrupted),
  `--tail <n>` (trailing lines per service; `0` shows all).
- `ps`: `--file <compose file>`.
- `restart`: `--file <compose file>`.

`down`, `logs`, `ps` and `restart` act on the stack's containers and do not read the
sandbox's compose file, so they keep working if it is changed or broken.

> **`-f` gotcha — read carefully.** On `up` and `down`, `-f` means `--file`
> (the compose file). On `logs`, `-f` means `--follow`, and `--file` has **no** short
> form there. Same letter, different meaning per subcommand.

> **Services run under gVisor.** Every service gets the `runsc` runtime and
> `no-new-privileges`, like the agent's own container. Some compose settings are refused; see
> [what a compose file can use](docs/compose-networking.md#what-a-compose-file-can-use).

> **Compose files must match.** The stack runs the compose file from the sandbox workspace,
> after checking it. If it differs from your host's copy, `bubble compose up` refuses to
> start. Make the same edit in both places, bring the sandbox's version out with
> `bubble export`, or run [`bubble reset`](#bubble-reset).

---

## The persistent workspace

The first time a sandbox is used, its workspace is populated from your host project,
honoring `.bubbleignore`. After that it persists: `bubble shell`, `bubble run`
and `bubble compose up` resume the files the previous session left, including installed
dependencies and unexported work. Host changes are not copied in, and sandbox-only files are not deleted.

**Bringing host changes in.** Run [`bubble reset`](#bubble-reset), or `bubble run --sync` to copy
the host project in and run a command in one step. Both discard sandbox changes you have
not exported.

If the host project is on a different commit than when the workspace was copied, the next
`bubble shell`, `bubble run` or `bubble compose up` prints a note on stderr and continues.
Uncommitted host changes are not detected.

**One-time copy.** If no completed copy is recorded for a workspace — the sandbox was
created by an older bubble, or the last copy was interrupted — the next entry copies the
project in again and says so on stderr first. It refuses while this project has a live
session, a running or starting compose stack or an export in progress. `bubble status` shows this state
as `populated (will be re-imported from the host on next entry)`.
After an interrupted copy, `bubble export` and `bubble run --no-sync` refuse until
the next `bubble shell`, `bubble run` or `bubble compose up` has copied the project in again. Sandboxes from an older bubble can still be
exported first.

**Ending a session.** Closing the terminal, or stopping `bubble shell` with `SIGTERM` or
`SIGHUP`, ends the session: bubble removes its container in the VM and checks that it is gone,
like `bubble run` does. Files in the workspace stay. Sessions
cannot be detached: Ctrl-P Ctrl-Q goes to the program in the sandbox. A `SIGKILL` can leave the container running;
`bubble status` then shows "Own session live: yes".

**A VM that stops answering.** If the VM does not answer at the start of a command,
bubble gives up after about a minute and prints what to do. If trying again does not help, run
`limactl stop --force <vm>`, then run bubble again. This ends everything running in that VM (in the
shared VM, for every project). Saved workspace files stay, but files written in the last seconds may
be lost. A step that gets stuck later, such as a build or a copy, ends after 8 minutes. If a session that is already open freezes,
close its terminal first. Do not use `bubble destroy` for this: it deletes the workspace.

If Lima gets stuck while it starts a VM that is in fact ready, bubble notices after about two minutes
and goes on by itself.

**Files that change during a copy.** bubble records what it copies as a git snapshot on the
host, in `~/.config/bubble/sandboxes/<name>/base/`. If files change on the host while it copies,
it prints `copying again...` and copies once more. If they change a second time, it stops, names
the files, and asks you to stop whatever writes them, such as a build or a watcher.

**Concurrent shells.** Several `bubble shell` sessions can share one workspace. Nothing
locks files between them; the last writer wins. Copies into one workspace never overlap.

**What stays behind.** Anything the agent writes, including tokens and `.env` files, stays
in the VM until the workspace is re-imported or the sandbox is destroyed. The rest of the
workspace persists too, so `bubble compose up` treats it as untrusted: it refuses bind mounts
and `env_file` paths that a symlink takes outside the workspace, and variables in settings
that decide what a stack mounts or publishes. A `.env` file the agent wrote can still set
variables elsewhere, such as in `image:` or `environment:`.

## Other repos in the workspace

An agent working on one repo often needs to read another: a library it calls, or the
service whose API it uses. Add such repos with `--with`; each is copied in next to the
main one, read-only unless you add `:rw`. A writable repo is for a task that changes
several repos, such as an API and its client.

```
cd ~/work/app
bubble shell --with ~/work/acme/lib=acme-lib:rw --with ../../shared/c=libs/c
```

In the sandbox this gives `~/bubble/app` (writable, where the shell starts),
`~/bubble/acme-lib` (writable) and `~/bubble/libs/c` (read-only).

- `--with <path>[=<name>][:rw|:ro]` adds a repo. The name defaults to the host folder's name; give
  one after `=` when that name is taken or has characters other than letters, digits, `.`,
  `_` and `-`. A name has at most 3 parts separated by `/`. `--as <name>` names the main
  repo. Names are compared without regard to case, and `libs` cannot be used together
  with `libs/c`.
- Only the top folder of a git repo can be added. Worktrees and submodules are refused,
  because their `.git` points to a folder that is not copied. So is a repo that holds
  bubble's settings (`~/.config/bubble`), such as a git repo in `~/.config`. The path cannot contain `:`,
  `=` or control characters, or end in a space. Two paths count as the same folder when
  macOS says they are, whatever their spelling or case.
- The list is kept on the host and used again at every start, so `--with` is needed once.
  When there is more than one repo, every start lists them on stderr. `bubble repo ls`
  shows the list and `bubble repo rm <name>` removes a repo and its copy. The host folder
  is never touched. A repo whose host folder has moved or gone stops the start until you
  remove it, or remove it and add it again from its new place.
- Each repo is copied with its own `.bubbleignore`. Adding a repo copies only that repo,
  and needs the workspace to itself: it is refused while another session, a compose stack
  or an export for this project is live.
- When an added repo's host commit has moved, the next start prints a note. `bubble reset
  --repo <name>` copies that repo in again and keeps the rest of the workspace. A plain
  `bubble reset` and `bubble run --sync` copy every repo again.
- A read-only repo cannot be written to, so tools that write into a repo, such as
  `npm install` or a build, fail there; add it with `:rw` if it must be built. Compose uses
  only the main repo's compose file, and its bind mounts must stay inside the main repo.
- `:rw` or `:ro` on a repo that is already added changes its mode at the next start, and
  keeps the work in every repo. A plain `--with` keeps the mode it has. Going back to
  read-only, and `bubble repo rm` of a writable repo, are refused while its copy has
  changes that are not on the host; `bubble repo rm --force` drops them. `bubble reset
  --repo <name>` of a writable repo asks first, as `bubble reset` does.

### Named workspaces

To start the same repos and presets every time, from any folder, write them to
`~/.config/bubble/workspaces/<name>.yaml`:

```yaml
main: ~/work/app
presets: [claude-code, git-ssh]
repos:
  - path: ~/work/acme/lib
    name: acme-lib
    writable: true
  - path: ~/shared/c
```

```
bubble shell --ws acme
bubble run --ws acme -- make test
```

- This is the sandbox that `bubble shell` in the `main` folder uses. Write `main` as you
  would type it after `cd`, because the sandbox is named after that path. Two workspaces
  cannot have the same `main`; other repos can be in several.
- `main` cannot be your home folder, a folder around it, or one that holds bubble's settings
  or is inside them.
- `as:` names the main repo, like `--as`. `shared: true` uses the shared VM, like `--shared`.
- `repos:` follow the rules of `--with`, and are read-only without `writable: true`.
- Paths must start with `/` or `~/`. A preset name is looked up in
  `~/.config/bubble/presets/` and the built-ins, never in the current folder.
- Other flags can be added. A relative path in `--with`, `--preset` or `-f` starts at the
  folder you are in.
- Taking a repo out of the file does not remove it from the sandbox, because its copy may
  hold work. bubble prints the `bubble repo rm` command to run.
- `export`, `status`, `reset`, `repo`, `compose` and `destroy` take `--ws` too, so
  `bubble export --ws acme --apply` works from any folder. They act on the sandbox as it is:
  a repo you just added to the file is copied in by the next `shell` or `run`. A relative
  path in `export -o` or `compose -f` starts at the folder you are in.
- Every start with `--ws` prints the workspace's name and main folder. `bubble status` and
  `bubble ls` show the name of the workspace a sandbox belongs to, also when it was started
  without `--ws` from the `main` folder.
- bubble never reads a workspace file from a project, so an exported patch cannot add a
  repo or a preset to your next sandbox.

### Exporting several repos

With writable added repos, `bubble export` exports each writable repo, the main one
included, on its own, against that repo's own copy record. It writes `<name>.patch` per
repo to the output folder, with `/` in a name written as `+`, and lists every repo with
what changed. Read-only repos are never exported.

- `bubble export --repo <name>` exports one repo only.
- `bubble export --apply` applies each patch to its repo's host folder, as stored in the
  repo list. It checks every patch first, and changes no host repo if any of them does
  not apply. If a later step still fails, it says which repos were changed and which were
  not, and `--pending` settles the one that failed.
- A full export removes the patches bubble wrote earlier for this workspace's repos, so
  the folder holds only this export's patches. `--repo` replaces only that repo's patch,
  and says when older patches of other repos are still there.
- Making a writable repo read-only, or removing it, is refused while its copy has
  changes that are not on the host. Changes count as on the host once its folder holds
  them, committed or not, so `bubble export --repo <name> --apply` is enough. To drop
  them instead, `bubble reset --repo <name>` copies the repo in again from the host, and
  `bubble repo rm --force <name>` removes it.
- `-o` and `--stdout` take one patch, so they need `--repo <name>` when there is more than
  one writable repo.
- The `bubble-handoff` skill reviews one patch only, so it refuses a workspace with a
  writable added repo.

> **Read-only is not private.** The agent can read everything in an added repo, including
> its git history, and can send it out. Do not add repos that hold secrets or code you may
> not share with the agent.

---

## Tool presets

A **preset** is a named, declarative bundle of two things: the credential/config paths
a tool needs persisted inside the VM, and the shell that installs that tool into the
sandbox image. Nothing is installed unless you ask for it.

### Selecting a preset

```
bubble shell --preset claude-code                      # a built-in, by name
bubble shell --preset claude-code --preset cursor-agent # repeatable; order is install order
bubble shell --preset terraform-aws                     # ./terraform-aws.yaml or ~/.config/bubble/presets/terraform-aws.yaml
bubble shell --preset ./my-tool.yaml                    # a user preset, by cwd-relative path
```

- `--preset` is **repeatable**, and the order you give is the order the installs are
  layered into the image.
- A name with no slash (`terraform-aws`, or `terraform-aws.yaml`) is looked up in this
  order: in the current folder, then in `~/.config/bubble/presets/`, then among the
  built-ins. A bare name matches `<name>.yaml` or `<name>.yml`; if a folder has both,
  bubble asks you to name one by path. A file found this way must declare that name in
  its `name:` field. This also applies to `x.yaml` typed without `./`.
- A file in the current folder may **not** replace a built-in or one of your presets in
  `~/.config/bubble/presets/`: a cloned repo could ship its own `claude-code.yaml` or
  `tf.yml`. bubble refuses, and you select the file by path (`--preset ./tf.yml`) if you
  mean it. A file in `~/.config/bubble/presets/` may replace a built-in, with a warning,
  also when you run bubble from that folder.
- Anything with a slash (`./x.yaml`, `presets/x.yaml`, an absolute path) selects exactly
  that **file**, resolved relative to your current directory. Symlinks are followed.
- Identity is the preset's own `name:` field, not the argument you typed. Selecting
  the same preset twice — or a local file that declares `name: claude-code` alongside
  the built-in of that name — is an **error**.
- A `--preset` value may not contain a comma (`bubble status` round-trips the
  selection through a comma-joined marker line).

Changing the selection changes the image: bubble notices on the next `bubble shell`
and rebuilds.

### Listing presets and tab completion

`bubble presets ls` lists the presets `--preset <name>` can find: the built-ins, the
`.yaml`/`.yml` files in `~/.config/bubble/presets/`, and the files in the current folder
that parse as presets (other YAML, such as a compose file, is left out). Each row has a
status:

```
NAME           FROM      STATUS  PATH
claude-code    built-in  used    -
cursor-agent   built-in  used    -
git-ssh        built-in  used    -
github-cli     built-in  used    -
python-310     built-in  used    -
zsh            built-in  used    -
terraform-aws  user      used    /Users/you/.config/bubble/presets/terraform-aws.yaml
```

- `used`: what `--preset <name>` selects.
- `hidden`: another place with the same name comes first.
- `refused`: a current-folder file that would replace a built-in or one of your presets;
  select it by path to use it.
- `blocked`: kept out of reach by a refused or invalid file with the same name.
- `invalid`: the file does not load; the reason is listed below the table.

`--preset` completes the names of your presets and the built-ins. Presets from the current
folder are never offered by Tab, since a cloned repo could plant one; type the name or a
path. Load bubble's completion once in your shell, for example in `~/.zshrc` after
`compinit`:

```
autoload -Uz compinit && compinit
source <(bubble completion zsh)
```

(`bubble completion bash|fish|powershell` for other shells.)

### The bare default and the upgrade break

**With no `--preset`, a sandbox gets no credential mounts and no tool installs.** It is
a bare development container: git, curl, ripgrep, node, a shell.

This is a **deliberate behavioral break**, and it is not silent about it:

- After upgrading, **every existing sandbox rebuilds** on its next `bubble shell` — the
  image marker version changed, so even an otherwise-unchanged sandbox rebuilds once.
- It rebuilds to a **bare** image. `claude` and `cursor-agent` will be **gone** until
  you name them.
- A launch that drops presets from a sandbox that had them **warns before the rebuild
  starts**: it names what the current image was built with and prints the `--preset`
  flags to re-run with, so you can interrupt with Ctrl-C and keep your tooling. The
  warning does not block — your credentials are not deleted, they stay in the VM and
  come back as soon as you select the preset again.

To restore the pre-upgrade behavior exactly:

```
bubble shell --preset claude-code --preset cursor-agent
```

**Pass that on every launch.** Your `--preset` selection is **not** remembered across
launches. A `bubble shell` with no `--preset` is a request for a *bare* sandbox and
bubble honours it literally: the marker reads stale, the image rebuilds without your
tools, and `claude`/`cursor-agent` are gone again until you name them.

The marker records the selection so `bubble status` can report what the current image
was built from — not so you can omit the flags. Put the full command in a shell alias or
a project script.

**`bubble compose` is exempt, and so is `bubble status`.** Neither has a `--preset`
flag, so neither could ever be *told* a selection — and neither reads that silence as a
request for a bare image. They ask the marker what the sandbox was actually built from
and go from there. A `bubble compose up` against a preset sandbox will not rebuild it
and will not erase its selection. (Compose still rebuilds when the image is genuinely
out of date, for instance after a bubble upgrade.)

### The schema

The built-ins are the worked examples — they use the **exact same schema** as a
user-authored file, so read them rather than trusting a paraphrase:

- [`internal/preset/builtin/claude-code.yaml`](internal/preset/builtin/claude-code.yaml)
  — mounts only, no `path:` entries.
- [`internal/preset/builtin/cursor-agent.yaml`](internal/preset/builtin/cursor-agent.yaml)
  — mounts plus a `path:` entry, because its installer drops a binary somewhere not
  already on `PATH`.
- [`internal/preset/builtin/git-ssh.yaml`](internal/preset/builtin/git-ssh.yaml) and
  [`github-cli.yaml`](internal/preset/builtin/github-cli.yaml)
  — copy keys or a token from your Mac with `copy:`.
- [`internal/preset/builtin/python-310.yaml`](internal/preset/builtin/python-310.yaml)
  — no mounts, only a pinned download checked against its checksum.
- [`internal/preset/builtin/zsh.yaml`](internal/preset/builtin/zsh.yaml)
  — writes config files during `install:`.

| Field | Required | Meaning |
|---|---|---|
| `name` | yes | Preset identity. `[a-z0-9][a-z0-9-]{0,31}`. Compared as exact bytes — `Claude-Code` is not `claude-code`. |
| `mounts` | one of `mounts`/`install` | List of paths persisted in the VM and bind-mounted into the container. |
| `mounts[].path` | yes | **Home-relative** path, e.g. `.claude` or `.config/cursor`. Two selected presets may not claim the same path. |
| `mounts[].kind` | yes | `dir` or `file`. Nothing else. |
| `mounts[].mode` | yes | Octal permissions as a **quoted** string, e.g. `"0700"`. Quoted so `0700` cannot be read as decimal. Values above `0777` are rejected — setuid, setgid and sticky are not file permissions and have no business on a credential path. Applied on every launch, so tightening a mode takes effect on existing sandboxes too. |
| `mounts[].init` | no | Initial contents, `kind: file` only. Written only if the file does not already exist. |
| `path` | no | Entries appended to the image `PATH`, home-relative. Flattened across presets in selection order, first-wins. |
| `install` | one of `mounts`/`install` | Shell run at image build time to install the tool. |
| `verify` | no | Shell run at image build time to prove the install worked. A non-zero exit **fails the build**. |
| `copy` | no | Files to copy from your Mac into the sandbox at every start. Only for built-in presets and those in `~/.config/bubble/presets/`; see [below](#copying-files-from-your-mac). |
| `copy[].from` | yes | The file on your Mac, starting with `~/` or `/`. |
| `copy[].to` | yes | Home-relative path in the sandbox, directly inside a `kind: dir` mount of the same preset. |

**Every preset-authored path is home-relative, and that is not a convenience — it is
the isolation guarantee.** bubble owns the `/home/<run-user>/` prefix; a preset writes
`.claude`, never `/home/wanderer/.claude` and never `/Users/you/.claude`. An absolute path
or a `..` segment is rejected. The one place that names a host path is `copy[].from`, and
bubble accepts it only in built-in presets and your own.
Host files are **never live-mounted** into a bubble sandbox — your project is copied
in with rsync, and presets do not weaken that.

Paths are also restricted to plain ASCII `[A-Za-z0-9._/-]` (plus `_`), because they are
interpolated into a provisioning script that runs as root inside the VM.

### Pushing and signing commits with `git-ssh`

The built-in `git-ssh` preset lets the agent push to GitHub over SSH and sign its commits. It is
set up for GitHub only.
It uses keys made only for the sandbox. Create them once on your Mac, without a passphrase:

```
ssh-keygen -t ed25519 -N '' -f ~/.ssh/bubble-sandbox_auth
ssh-keygen -t ed25519 -N '' -f ~/.ssh/bubble-sandbox_signing
git config -f ~/.ssh/bubble-sandbox_identity user.name "Your Name"
git config -f ~/.ssh/bubble-sandbox_identity user.email "you@example.com"
```

On GitHub, add `bubble-sandbox_auth.pub` as an **Authentication Key** and
`bubble-sandbox_signing.pub` as a **Signing Key**. The email must be a verified one on that
account. Then select the preset:

```
bubble shell --preset claude-code --preset git-ssh
```

The preset installs git and an SSH client if the image lacks them. With your own Dockerfile
(`-f`), that needs `sudo` without a password, and git must be 2.34 or newer.

> **The agent, and any code it runs, can read these keys and send them out.** Its work can
> reach GitHub without `bubble export` and your review.
>
> - An Authentication Key can read and write **every repo its account can**. To limit it to
>   one repo, add `bubble-sandbox_auth.pub` as a **deploy key** with write access to that repo
>   instead, or use a separate GitHub account.
> - **Verified** on these commits means that they were signed in the sandbox, not that you wrote
>   or reviewed them.
> - Protect the main branch, so that a push there needs a reviewed pull request, and apply the
>   rule to administrators too: the key has the rights of its account.
> - A push to any branch can change a GitHub Actions workflow, which may run with the repo's
>   secrets.
> - Dropping the preset leaves the keys in the VM. To revoke them, delete them on GitHub.

### Issues and pull requests with `github-cli`

The built-in `github-cli` preset adds GitHub's `gh` command, for example to open pull requests.
You do not need it to push or sign commits. `gh` cannot use an SSH key, so it needs a token:

1. [Create a fine-grained token](https://github.com/settings/personal-access-tokens/new) with an
   expiry date, only for the repos the agent works on. Give it *Pull requests: Read and write*,
   *Issues: Read and write* and *Contents: Read-only*.
2. Copy the token and save it on your Mac:

   ```
   (umask 077; pbpaste > ~/.config/bubble/sandbox-github-token)
   ```

Then select both presets:

```
bubble shell --preset claude-code --preset git-ssh --preset github-cli
```

When the token expires, save a new one the same way. The next start picks it up.

> **The agent, and any code it runs, can read this token and act on GitHub in your name.** With
> *Contents: Read-only* the token itself cannot push or merge; pushing goes through the
> `git-ssh` key. To revoke the token, delete it on GitHub.

### A zsh shell with `zsh`

`bubble shell --preset zsh` opens zsh instead of bash, with a ready-made `.zshrc`: completion,
history search with the arrow keys, and a prompt with 🫧, the folder and the git branch. The history
is kept between sessions. Nothing is copied from your Mac's own `.zshrc`. `bubble run` commands
still start from bash.

### Copying files from your Mac

A preset in `~/.config/bubble/presets/` can copy files from your Mac into the sandbox:

```yaml
name: my-tool

mounts:
  - path: .my-tool
    kind: dir
    mode: "0700"

copy:
  - from: ~/.my-tool/sandbox-token
    to: .my-tool/token
```

Among the built-ins, only [`git-ssh`](internal/preset/builtin/git-ssh.yaml) and
[`github-cli`](internal/preset/builtin/github-cli.yaml) do this.

- The files are copied at every `bubble shell` and `bubble run`, so a replaced key arrives
  with the next start. bubble names each file it copies, never its contents. Changing the preset
  itself rebuilds the image.
- If a file is missing or cannot be read, bubble says which one and does not start the sandbox.
  Each must be a regular file of at most 1 MiB.
- A copied file belongs to the sandbox user with mode `0600`. It is never part of the image or
  the build log. Dropping the preset, or an entry from it, does not delete the copy in the VM.
- A preset anywhere else that uses `copy:` is refused, also when you select it by path: a cloned
  repo could ship one that takes your keys.

> **Anything in the sandbox can read a copied file and send it out.** Use a key or
> token made only for the sandbox, with no more access than it needs.

### Presets are code — only run presets you trust

> **A preset's `install:` and `verify:` are arbitrary shell.** They execute at **image
> build time, inside the VM, as the non-root run user**. bubble does not inspect,
> sandbox, or sanitize them; only the build can judge them.
>
> **Only run presets you trust.** This is the same trust level as `bubble shell -f`
> with someone else's Dockerfile — you are running their code.

A related note: **build output is logged.** If a preset's install echoes a token or key,
that secret lands in `build.log`. The file is mode `0600` under your own
`~/.config/bubble/sandboxes/<name>/`, but it is on disk in plaintext.

### When a preset fails

- **Malformed, unknown, duplicated, or path-escaping** — rejected **before the VM is
  touched**. All faults in a preset are reported at once, not one per retry.
  ("Duplicated" here means the same preset named twice.)
- **Two selected presets claiming the same `mounts[].path`** — also rejected before the
  VM is touched. Each path may be claimed once per selection; otherwise whichever
  preset happened to be emitted last would silently win the mode and the seed content.
  One preset listing the same path twice is rejected for the same reason.
- **A path whose `kind` changed since the sandbox was built** — caught inside the VM,
  by name. Selecting a preset that wants `.x` as a file on a sandbox where an earlier
  preset created `.x` as a directory cannot be reconciled automatically; bubble says
  which path and which kind, and you remove it or drop the preset.
- **A failing `install:` or `verify:`** — the build fails, no image marker is written,
  and **no sandbox launches**. bubble never hands you a half-provisioned sandbox with
  some tools installed and others silently missing.
- Wherever a build failed, the pointer is the same:
  `~/.config/bubble/sandboxes/<name>/build.log`.

### Composition

**With `-f` (custom Dockerfile).** `bubble shell -f ./My.Dockerfile --preset claude-code`
builds in two stages: your Dockerfile is built **first, byte-for-byte unmodified**, and
checked against the run contract (the run user exists and owns a writable home). Only
then are the preset layers added on top, as the run user. If your Dockerfile ends on
`USER root`, preset artifacts are still owned by the run user, not root.

`-f` **alone**, with no `--preset`, is unchanged: a single raw build of exactly your
file, as it has always been.

**With `--shared`.** Inside the shared VM each project stores its agent credentials in
its **own** per-project location, so no project can read another's. The container-side
path is identical for every project, so the agent finds its config where it expects.

The first `--shared` launch after upgrading prints a one-time notice explaining that
**you will be asked to log in once for this project**, even if another project in the
shared VM is already logged in. That is expected, not a failure. The old pooled
credential directories from before this change are left in place and untouched — no
migration copies them forward. They go away with `bubble destroy --shared`.

### Inspecting what you have

```
bubble status     # includes a "Presets:" line
```

`Presets:` names what the current image was actually built from, or `none` for a bare
sandbox. It reads the image marker, so it tells you what is *in the image*, not what
you typed most recently.

There is deliberately **no catalog command**. To learn what a built-in does, read its
YAML — that is what makes built-ins useful as worked examples in the first place.

---

## Command reference

### `bubble ls` (alias `list`)

Read-only. Lists every bubble VM (per-project and the shared VM) with its state and
sizing and [named workspace](#named-workspaces), and under each running VM the
bubble-managed running containers grouped by compose stack plus the shell session container. The current project's VM is marked
with `* `. It **never** creates, starts, builds, or destroys anything, and exits `0`
regardless of sandbox state — a non-zero exit means fleet enumeration itself failed
(e.g. `limactl` unavailable).

```
bubble ls
```

### `bubble status`

Read-only. Reports the sandbox VM state, image/session state, shared-vs-per-project
mode and VM name, key paths (sandbox dir, output/export dir, patch file, log file),
and resource sizing for the current project. It **never** mutates and exits `0`
regardless of state.

```
bubble status
bubble status --log     # also print host log files + a tail of in-VM logs when running
```

It also names the [named workspace](#named-workspaces) the project belongs to, if any, and
lists the repos in the workspace, with the host folder of each added one.

### `bubble reset`

Clears the sandbox workspace and copies the host project in again, honoring `.bubbleignore`.

```
bubble reset            # asks for confirmation first
bubble reset --force    # skip the prompt (short form: -y)
bubble reset --repo lib # copy only the added repo `lib` in again
```

Added repos are copied in again too. `--repo <name>` copies only that repo and keeps
everything else. For a read-only repo it asks for no confirmation; for a writable one it
discards that repo's unexported changes, so it asks first like a full reset.

- It discards everything in the workspace that is not in the host project. Run
  `bubble export` first to keep unexported work.
- Without a terminal it refuses unless you pass `--force`.
- It refuses while this project has a live session, a running or starting compose stack or an export in
  progress. Other projects in the shared VM never block it.
- It uses the VM this project is bound to, and never creates a sandbox or rebuilds the image.

### `bubble destroy`

Removes the sandbox and all its changes.

```
bubble destroy            # destroy this project's per-project sandbox
bubble destroy --shared   # destroy the single global shared VM (bubble-shared)
```

Destroy also removes everything bubble keeps for that VM under `~/.config/bubble`:
its sandbox dir (`sandboxes/<name>/` — logs, binding, markers, staged ssh config) and
its export dir (`output/<name>/`, **including `changes.patch`**). Apply or copy any
export you want to keep before destroying.

- If the project runs in the shared VM and has no per-project VM, there is nothing to
  destroy locally — bubble points you to `bubble destroy --shared`.
- If the project runs in the shared VM and still has an old per-project VM, `bubble destroy`
  removes only that VM. The project's files under `~/.config/bubble` and its exports stay,
  because they belong to its sandbox in the shared VM.
- `destroy --shared` **refuses** while any session is live in the shared VM.
- `destroy --shared` **prompts `[y/N]`** when other projects are still bound to the
  shared VM, since removing it discards all their in-VM workspaces.

---

## Known Limitations

bubble is honest by design. These are real constraints, not roadmap teases.

### `sudo` is non-functional inside the agent sandbox

Inside the sandboxed agent container, **`sudo` does not work**. The container runs
under gVisor (`runsc`) with `--security-opt=no-new-privileges` applied on **every**
container, so privilege escalation is blocked by design. (bubble's own in-VM
orchestration does use `sudo nerdctl` — but that runs at the **VM-host** layer, not
inside the agent container. The constraint is specifically about `sudo` from within
the agent's sandbox.)

### macOS only

bubble is **macOS-only** with no Linux path in v1 — it is built directly on Lima,
which is macOS-native.

### Other real friction points

- **gVisor ptrace-mode slowness (arm64).** On arm64, the nested VM does not expose
  KVM, so gVisor falls back to **ptrace mode** — fully functional for interactive AI
  agent use, but slower than KVM-mode gVisor.
- **Blocked syscalls.** gVisor blocks some syscalls (raw sockets, FUSE, `ptrace`).
  Claude Code's normal assistant mode does not exercise these, but code that needs
  them will not work inside the sandbox.
- **gVisor runtime everywhere.** Every container uses the `runsc` (gVisor) runtime —
  there is no way to opt a sandbox container into the host kernel.
- **Export-only model — no automatic sync back to host.** Changes the agent makes stay
  inside the sandbox; nothing lands on your host automatically. The only way back is
  `bubble export` (or `bubble export --apply`). This is intentional isolation, not a
  missing feature.
- **One sandbox per project directory.** The sandbox is named deterministically from
  the directory's absolute path, so each directory maps to exactly one sandbox.
- **Host edits do not flow into a populated workspace.** See
  [The persistent workspace](#the-persistent-workspace).
- **Unsigned binary.** The v1 binary is unsigned; you clear Gatekeeper with
  `xattr -d com.apple.quarantine <binary>` (see Installation).
- **No tooling by default.** A sandbox with no `--preset` has no agent installed and no
  credential mounts. Six built-in presets ship (`claude-code`, `cursor-agent`, `git-ssh`, `github-cli`, `python-310`, `zsh`); anything
  else you write yourself. See [Tool presets](#tool-presets).
- **A preset is code you are trusting.** `install:`/`verify:` are arbitrary shell run at
  image build time inside the VM. bubble does not inspect them.
- **No preset catalog command.** To see what a built-in does, read its YAML under
  `internal/preset/builtin/`.
- **Shared-VM credentials do not pool.** Each project in `bubble-shared` keeps its own
  agent credentials, so each project logs in once. Pooled credential directories from
  before this change are abandoned in place, not migrated; `bubble destroy --shared`
  removes them.
- **Stale-bridge friction on shared-VM compose.** After a previous `compose down`, a
  stale CNI bridge can block recreating the project network. bubble tells you exactly
  how to clear it (run `bubble compose down` for the project, or
  `sudo nerdctl network rm <net>` inside the shared VM, then retry).

---

## Working on bubble inside bubble

`Dockerfile.bubble` has Go and the tools that bubble's unit tests need:

```
bubble shell -f Dockerfile.bubble --preset claude-code
go test ./...
```

The integration tests start real VMs, so run those on the Mac.

## Security

Please report vulnerabilities privately; see [SECURITY.md](SECURITY.md).

---

## License

bubble is **source-available**, not open source. It is licensed under the **Bubble Small
Business License 1.0.0**. This section is a summary; the [`LICENSE`](LICENSE) file is what
binds.

| Who you are | Cost |
| --- | --- |
| Personal use: study, hobby projects, experiments, with no commercial application anticipated | Free |
| Other noncommercial use, outside business and paid work | Free |
| Schools, universities, public research organizations, charities, government institutions and the other organizations listed in the license, if not run for profit or controlled by a for-profit business | Free at any size |
| A company with **fewer than 250 people** (employees plus independent contractors) **and less than 10,000,000 USD revenue** in the prior tax year | Free, including commercial use |
| A company that passes either limit while already using bubble | Free for 90 more days, then needs a paid commercial license |
| Any larger company | Free to evaluate for 30 days, once per company, then needs a paid commercial license |

Both limits must be met, and both are counted across the whole corporate group: parent
companies, subsidiaries, branches and any other organization under common control are
added together. A small subsidiary of a large group counts as the large group.
Investment does not count as revenue, and there is no limit on how much a company may raise.

You may change bubble for any use that is allowed above. You may redistribute it, as long as
everyone who gets a copy from you also gets the license text and its `Required Notice:`
lines; they need their own right to use it. The code and patches you make with bubble are
yours, and you can copy its YAML preset files into any project freely.

### Contractors and agencies

If you use bubble for work done specifically for a client, both you and the client must
qualify for free use. If either of you does not, that work needs a commercial license.
Either of you can get it, and one license that covers the work is enough.

| Example | Cost |
| --- | --- |
| An agency uses bubble to develop or operate a solution for a company over the limits | Paid |
| An agency within the limits uses bubble for its own internal work, and has a company over the limits as a customer | Free |
| A startup within the limits builds a general-purpose product using bubble and sells subscriptions to a company over the limits, which does not use or deploy bubble itself | Free |
| The same startup builds a custom integration just for that company | Paid |
| An agency within the limits builds a system for a university, charity or government body of any size that is not run for profit | Free |
| A university or charity does paid work for a company over the limits | Paid |
| A company over the limits only sponsors a university's research, and the results are made public | Free |
| Anyone offers bubble, or a service whose main purpose is running customers' code or agents in its sandboxes, to companies over the limits | Paid |

### Commercial licenses

If your company is already over either limit, get a commercial license before using bubble
beyond the 30-day evaluation. If it passes a limit while using bubble, you have 90 days to
get one.

To ask for one, write to bubble@devs.team.

### Contributing

Please write to the same address before sending code. Outside contributions need a separate
agreement, so that they can also be included in commercial licenses.
