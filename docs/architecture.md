# Architecture

> **Optional background.** You do not need this document to use bubble. The
> [README](../README.md) is the complete standalone story — install, quickstart, and
> every core flow (`shell` / `export` / `compose`) work end-to-end from the README
> alone. This file is deep-dive material for readers who want to understand *why* the
> runtime is layered the way it is and *how* the credential model stays isolated.

## The layering

bubble nests four layers, each one contained by the one above it:

```
+-----------------------------------------------------------------+
| Host (your Mac)                                                 |
|   - your real working tree lives here, untouched                |
|   - `limactl` drives the VM below                               |
|                                                                 |
|   +---------------------------------------------------------+   |
|   | Lima VM (Linux guest, vmType: vz)                       |   |
|   |   - containerd + nerdctl + gVisor installed here        |   |
|   |   - VM-native credentials live here (see below)         |   |
|   |                                                         |   |
|   |   +-------------------------------------------------+   |   |
|   |   | gVisor container (runsc runtime)                |   |   |
|   |   |   --security-opt=no-new-privileges              |   |   |
|   |   |   joined to a per-project CNI network           |   |   |
|   |   |                                                 |   |   |
|   |   |   +-----------------------------------------+   |   |   |
|   |   |   | Your code (rsynced copy of the project) |   |   |   |
|   |   |   +-----------------------------------------+   |   |   |
|   |   +-------------------------------------------------+   |   |
|   +---------------------------------------------------------+   |
+-----------------------------------------------------------------+
```

This is the same `[Host] => [Lima VM] => [gVisor container] => [your code here]`
picture from the README's "how it works" section, expanded one level of detail per
layer.

### Host

Your Mac. Nothing the agent does reaches it until you explicitly run `bubble export`.
bubble never edits your real working tree during a session; the host is a launcher and
the eventual destination for a reviewed patch, nothing more. bubble talks to the VM by
shelling out to `limactl` directly (`internal/vm` drives `limactl shell <vm> -- ...`)
— there is no host-level container runtime involved.

### Lima VM

A Linux VM managed through Lima's `limactl` CLI, running under the `vz` virtual-machine
type on Apple Silicon. bubble generates and drives the VM configuration for you — you
never hand-write Lima YAML. Inside the VM live the container toolchain (containerd +
nerdctl), the gVisor runtime (`runsc`), and the CNI plugins, all installed by bubble's
one-time first-run provisioning. Every container operation bubble performs is a
`sudo nerdctl ...` call executed *inside* this VM (for example the sandbox shell is
launched via `sudo nerdctl run --rm -it --runtime runsc ...` in
`internal/vm/shell.go`). That `sudo` runs at the VM-host layer — it is not available to
the agent inside the container (see the credential and privilege notes below).

### gVisor container (`runsc`)

Every sandbox container runs under the gVisor `runsc` runtime with
`--security-opt=no-new-privileges` — both flags are applied unconditionally on every
container bubble starts (`internal/vm/shell.go`, `internal/vm/export.go`). gVisor gives
the agent a user-space kernel: syscalls are serviced by gVisor rather than passed
straight to the host kernel, and privilege escalation inside the container is blocked.
On Apple Silicon the nested VM does not expose KVM, so gVisor runs in **ptrace mode** —
fully functional for interactive AI-agent use, just slower than KVM-mode gVisor. gVisor
also blocks a handful of syscalls (raw sockets, FUSE, `ptrace`); Claude Code's normal
assistant mode does not exercise them.

### Your code — rsync-copy, not bind mount

bubble **rsyncs** your project into the container's workspace rather than bind-mounting
your host directory into it. This is the isolation boundary that makes the whole tool
safe: because the agent works on a *copy*, anything it does — including destructive
edits, `rm -rf`, or a runaway refactor — stays inside the sandbox and never touches
your real working tree. A bind mount would give the agent a live handle on your host
files and defeat the "zero changes land on the host until you export" guarantee. The
only path back to the host is a patch you review and apply with `bubble export` (see
the [README's `bubble export` section](../README.md#bubble-export)).

## The VM-native credential model

bubble uses a **VM-native credential model**. This is the single most important thing
to understand about how the sandbox stays isolated, and it is worth stating precisely
because bubble's own built-in `--help` text describes it loosely (see the note at the
end of this section).

- The agent's credential files (`~/.claude` and `~/.claude.json`) exist **only inside
  the Lima VM**.
- They are **created empty by first-run provisioning** — bubble does not copy anything
  from your host into them.
- They are **never synced from, and never mounted from, your host.** Your host's own
  Claude credentials are never exposed to the sandboxed agent.
- Every container **bind-mounts them read-write** from the VM (you can see the
  `-v .../.claude:.../.claude` and `-v .../.claude.json:.../.claude.json` mounts in
  `internal/vm/shell.go`). The `~/.cursor` directory is mounted the same way but is
  currently unused — Cursor Agent was dropped from scope, so only Claude Code is
  installed.
- You authenticate **once** with `claude login` inside a `bubble shell` session, and
  that login **persists for the lifetime of the VM** across every future container spun
  from it.

So the credential story is: your host credentials stay on your host; the sandbox has
its own set, seeded empty, that you populate once by logging in inside the VM.

> **Docs vs. help text.** `bubble`'s built-in `--help` (`internal/cli/root.go`)
> currently describes the credential flow loosely, as if host credentials were mounted
> into the sandbox. That wording is inaccurate — the real model is VM-native as
> described above — and is flagged for a future code reconciliation. This document and
> the README are the accurate source of truth; do not read the help text's loose
> phrasing as the real behavior.

## Per-project VM vs. the single shared VM

bubble has two VM models:

- **Per-project VM (default).** Each project directory gets its own Lima VM. The
  sandbox is named deterministically from the directory's absolute path, so re-running
  `bubble shell` from the same directory always resumes the same sandbox, and each
  directory maps to exactly one sandbox.
- **Single shared VM (`bubble-shared`, opt-in).** Running `bubble shell --shared` binds
  the project to one global shared VM instead of spinning up a per-project one. This is
  useful when you want several projects to share a single VM's provisioning cost. Once
  a project is bound to the shared VM, bubble refuses to silently switch it back to a
  per-project VM — you re-run with `--shared` to keep using it.

### Uniform, binding-based VM resolution

Every stateful command resolves *which* VM to act on the same way: it reads the
project's binding, and if the binding mode is shared it targets `bubble-shared`,
otherwise it targets the per-project name. This one rule is applied uniformly across
`shell`, `export`, `compose`, `status`, `ls`, and `destroy` (for example
`resolveComposeVM` in `internal/cli/compose.go` reads the binding and returns
`vm.SharedVMName` when the mode is shared). Because the resolution is uniform, the
shared-vs-per-project choice behaves consistently no matter which command you run — you
bind once with `bubble shell --shared`, and every later command follows the binding
automatically.

## Read-only vs. mutating commands

bubble's commands fall into two side-effect classes, and each command states its class
in its own help text:

- **Read-only.** `bubble ls` and `bubble status` inspect state and **never** create,
  start, build, or destroy anything. They exit `0` regardless of sandbox state — a
  non-zero exit means the inspection itself failed (for example `limactl` being
  unavailable), not that your sandbox is in a bad state.
- **Mutating.** `bubble shell` and `bubble compose up` ensure/create the VM and
  containers; `bubble destroy` tears them down; `bubble export --apply` writes into your
  host working tree. These are the commands that change state — on the VM, or (only for
  `export --apply`) on your host.

Knowing the class tells you what is safe to run at any time: the read-only commands are
always safe to poke at, and only the mutating commands change anything.

---

*For the compose lifecycle and network isolation, see
[compose-networking.md](compose-networking.md). For error-string-keyed recovery steps,
see [troubleshooting.md](troubleshooting.md).*
