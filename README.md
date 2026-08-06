# bubble

**Isolated AI agent sandboxes via Lima VM + gVisor.**

`bubble` is a macOS-only Go CLI that spins up isolated AI agent sandboxes using a
Lima VM with gVisor (`runsc`) containers. It rsyncs your current project into the
sandbox and drops you into a shell where Claude Code is ready to run. Credentials
live inside the VM (never synced from your host) and persist across sessions once
you `claude login` inside a session — and **zero changes land on your host until
you explicitly export a patch.**

One command — `bubble shell` — gets you a fully isolated, credential-ready AI
agent environment for any project on your machine.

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
- **Your code here** — your project is rsynced into the container so the agent can
  read and edit it in place, isolated from the real working tree on your host.

### Credentials are VM-native

bubble uses a **VM-native credential model**. The agent's credential files
(`~/.claude` / `~/.claude.json`) exist **only inside the Lima VM**. They are created
empty by first-run provisioning and are **never synced from — or mounted from — your
host**. Every container bind-mounts them read-write, so once you authenticate **once**
with `claude login` inside a `bubble shell` session, that login persists for the
lifetime of the VM across every future container spun from it.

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
- **Lima >= 0.21.0** — enforced at runtime by bubble's preflight check. If `limactl`
  is missing or too old, bubble refuses to run and tells you to
  `brew install lima` / `brew upgrade lima`.

---

## Installation

bubble is installed **from source** today. (A Homebrew tap is planned — see below.)

### Clone and build

```
git clone https://github.com/akovrov/bubble.git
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

### Homebrew tap — planned

A Homebrew tap (via goreleaser) is on the roadmap. It is **not shipped yet**, so
there is intentionally no `brew`/curl install command here — bubble will not tell you
to run a command that fails today. Build from source until the tap ships.

---

## Quickstart — your first sandbox

From any project directory:

1. **Install** bubble (see above) so `bubble` is on your `PATH`.
2. **Enter a sandbox** — from your project's root:

   ```
   bubble shell
   ```

   This creates (or resumes) the sandbox for this directory, rsyncs your project
   in, and drops you into a shell inside the gVisor container.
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

   `--apply` writes the agent's diff into your real working tree without committing.
   Review it and commit yourself.

That's the full loop: **install → `bubble shell` → `claude login` → run agent →
`bubble export`.**

---

## Core flows

### `bubble shell`

Creates or resumes the sandbox for the current project directory and drops you into a
container shell. The sandbox is named deterministically from the directory's absolute
path, so re-running `bubble shell` from the same project resumes the same sandbox.

```
bubble shell                       # per-project sandbox (default)
bubble shell --shared              # run inside the single global shared VM
bubble shell --network mynet       # attach the container to a specific CNI network
bubble shell -f ./Dockerfile.dev   # build the sandbox image from a custom Dockerfile
```

- `--shared` runs the project inside the single global shared VM (`bubble-shared`)
  instead of a per-project VM. If a per-project VM for this directory still exists,
  bubble **warns** that it is consuming resources (remove it with `bubble destroy`).
- Once a project is bound to the shared VM, bubble **refuses to silently switch it
  back** to a per-project VM — re-run with `--shared` to continue there.
- `--network <name>` attaches the container to that CNI network (created if missing),
  overriding the auto-joined per-project network.
- `-f, --file <Dockerfile>` builds the sandbox image from your Dockerfile instead of
  the embedded default. The path is validated: it must exist, not be a directory, and
  be readable.

### `bubble export`

Captures the agent's sandboxed changes as a patch you can review and apply on the
host. Internally it runs `git diff --binary` inside the sandbox, relative to your
host's `HEAD`. By default the patch is written to:

```
~/.config/bubble/output/<slug>/changes.patch
```

Untracked files (never `git add`-ed) are captured **by default** as new-file
additions. Common uses:

```
bubble export                      # write the patch to the default path
bubble export --apply              # apply directly to the host working tree
bubble export --apply --merge      # apply with git apply --3way conflict markers
bubble export --dry-run            # preview diffstat + untracked list; write nothing
bubble export -o ./changes.patch   # write to a specific path
bubble export --stdout             # stream the patch to stdout
bubble export --no-untracked       # tracked-only export (exclude untracked files)
```

- `--apply` is **terminal**: it lands changes in your host working tree in one step,
  keeps the index clean, and **never auto-commits** — you review and commit yourself.
- `--merge` opts into `git apply --3way` (merge-where-possible with conflict markers)
  and is only valid together with `--apply`.
- `--dry-run` previews a diffstat plus the untracked-file list, writing and applying
  nothing.
- `-o, --output PATH` writes the patch to `PATH` (`-` streams to stdout); `--stdout`
  is sugar for `-o -`, with human-facing output routed to stderr so stdout stays a
  clean patch.
- `--no-untracked` restores the tracked-only export.

**Requirements / guard:** `export` needs an existing sandbox — run `bubble shell`
first if none exists. It also requires your host's `git rev-parse HEAD` to match the
sandbox's; if they have diverged, re-run `bubble shell` to resync the workspace before
exporting again.

**Mutually exclusive combinations** (each errors out):

- `--dry-run` + `--apply`
- `--apply` + `-o/--output` (apply is terminal)
- `--apply` + `--stdout` (apply is terminal)
- `--merge` without `--apply`
- `-o/--output` + `--stdout`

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

- `up`: `-f, --file <compose file>` (override auto-detection), `--no-sync` (skip the
  workspace rsync before bringing the stack up).
- `down`: `-f, --file <compose file>`, `-v, --volumes` (also remove named volumes).
- `logs`: `--file <compose file>`, `-f, --follow` (stream until interrupted),
  `--tail <n>` (trailing lines per service; `0` shows all).
- `ps`: `--file <compose file>`.
- `restart`: `--file <compose file>`.

> **`-f` gotcha — read carefully.** On `up` and `down`, `-f` means `--file`
> (the compose file). On `logs`, `-f` means `--follow`, and `--file` has **no** short
> form there. Same letter, different meaning per subcommand.

---

## Command reference

### `bubble ls` (alias `list`)

Read-only. Lists every bubble VM (per-project and the shared VM) with its state and
sizing, and under each running VM the bubble-managed running containers grouped by
compose stack plus the shell session container. The current project's VM is marked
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
- **Unsigned binary.** The v1 binary is unsigned; you clear Gatekeeper with
  `xattr -d com.apple.quarantine <binary>` (see Installation).
- **Claude Code only — Cursor Agent dropped.** As of the current scope, only Claude
  Code is installed in the sandbox image. The `~/.cursor` VM-native mount still exists
  in code but has no CLI to populate it.
- **Stale-bridge friction on shared-VM compose.** After a previous `compose down`, a
  stale CNI bridge can block recreating the project network. bubble tells you exactly
  how to clear it (run `bubble compose down` for the project, or
  `sudo nerdctl network rm <net>` inside the shared VM, then retry).
