# Compose & Networking

> **Optional depth.** You do not need this document to use `bubble compose`. The
> [README's `bubble compose` section](../README.md#bubble-compose) covers the full
> subcommand surface and flags and is enough to run a stack. This file goes deeper on
> *how* the in-VM compose orchestration works, *how* per-project networks keep
> coexisting stacks isolated, and *what* the stale-bridge friction is and how to clear
> it.

## How bubble drives compose

`bubble compose` does not run Docker or Compose on your host. It drives
`nerdctl compose` **inside the Lima VM**, on a dedicated per-project CNI network, from
inside the sandbox. Every subcommand — `up`, `down`, `logs`, `ps`, `restart` — follows
the same path (`internal/cli/compose.go`): resolve the current directory's sandbox
name, resolve the compose file, resolve which VM to target, ensure that VM exists, then
dispatch the operation into it. The actual orchestration is a
`sudo nerdctl compose -p <proj> -f <file> -f <override> ... up -d` executed in the VM
(`internal/vm/compose.go`).

### What a compose file can use

Every service runs under gVisor (`runsc`) with `no-new-privileges`. bubble adds both through
an override file and checks after `up` that every running service has gVisor.

`up` checks the workspace copy of the compose file, then runs a root-owned copy of exactly
those bytes, so the sandboxed agent cannot change the file in between. It refuses:

- **Service settings that are not on the allowed list**, such as `build`, `privileged`,
  `cap_add`, `devices`, `pid`, `ipc`, `network_mode`, `runtime`, `security_opt`, `sysctls`,
  `extends`, `volumes_from`, `secrets` and `configs`. They are refused even when set to
  `false`. The list is `allowedComposeServiceKeys` in `internal/vm/compose_check.go`.
- **Top-level `include`, `secrets` and `configs`**, volumes with `driver_opts` or a driver
  other than `local`, custom YAML tags, and files with more than one YAML document.
- **Paths outside the project**, in bind mounts and `env_file`. They are resolved inside the
  VM as well, so a symlink cannot lead out of the workspace. This includes `.env`.
- **Variables (`${VAR}`)** in volumes, `env_file` and `ports`. Compose fills them from a
  `.env` file the agent can write. Variables still work elsewhere, for example in `image`
  and `environment`.
- **Volume entries that can be read two ways:** one-letter volume names, a colon inside a
  path, control characters, and variables anywhere in an entry.
- **`..` in a path**, even when the result stays inside the project. A symlink before it can
  change where it leads.
- **Explicit YAML tags** such as `!!str`. bubble runs a plain rewritten copy of the file, with
  anchors and merges written out, so nerdctl reads exactly what was checked.
- **Labels reserved for the container runtime** and for bubble, such as `containerd.io/...` and
  `com.docker....`. One of them can make containerd run a program as root in the VM.
- **Logging** other than `json-file` with `max-size` and `max-file`.

The sandbox's compose file must also be identical to your host's. To run a version the agent
edited, bring it out with `bubble export` first.

One gap remains: paths are resolved just before the stack starts, so an agent running at that
moment could swap a directory for a symlink in between. Exit the agent's session before
running `bubble compose up` if that matters to you.

### The per-project CNI network and the loopback patch

Before bringing a stack up, bubble ensures a per-project CNI network exists. The
network is named `<project>_default`, derived from the project's sandbox name
(`networkNameFor` in `internal/vm/network.go`). That derivation is what keeps two
projects' networks distinct.

Crucially, the network is **loopback-patched**. Under the gVisor `runsc` runtime, a
container joined to an *unpatched* CNI network comes up with its loopback device down —
the container hangs or its in-container `localhost` traffic fails. bubble works around
this by prepending a `{"type":"loopback"}` plugin to the network's CNI conflist
(`patchLoopbackConflist` in `internal/vm/network.go`) so `runsc` joins cleanly. This is
the same CNI loopback fix called out in the project's container-layer constraints: it
is **required** when gVisor is the runtime, and containers hang without it. When bubble
brings a stack up it makes compose adopt this pre-created, loopback-patched network
rather than letting compose create its own unpatched bridge.

If bubble ever detects a network that is *not* loopback-patched, it refuses to use it
and tells you exactly why — that the network "must be loopback-patched — an unpatched
network comes up with its loopback device down inside a runsc container" — and how to
fix it (re-create the network by re-running `bubble shell`, or bring the stack up with
`bubble compose up`). See `internal/vm/shell.go`.

## Coexisting stacks in the single shared VM (COMPOSE-10)

When a project is bound to the shared VM (via `bubble shell --shared`), all of its
compose subcommands run inside `bubble-shared` automatically — the binding, not a flag,
selects the VM. `resolveComposeVM` (`internal/cli/compose.go`) reads the project
binding and returns the shared VM name in shared mode, mirroring how `bubble export`
auto-detects the shared VM. There is deliberately **no `--shared` flag on compose**: to
run an unbound project in the shared VM you first run `bubble shell --shared` (which
writes the binding), then compose follows it.

Multiple projects can run their stacks in the one shared VM at the same time without
colliding, because bubble's scoping is per-project by construction:

- **Project name (`-p <proj>`)** — the compose project name is derived per-project
  (`composeProjectNameFor`), so each stack's containers are namespaced separately.
- **Network (`<proj>_default`)** — each project gets its own derived CNI network
  (`networkNameFor`), so stacks do not share a bridge.
- **Workspace** — in shared mode each project is copied into its own per-project
  subdirectory of the VM workspace, so the copied source trees never overlap.

A `bubble compose down` in the shared VM stays strictly scoped to `-p <proj>` and its
`<proj>_default` network — it removes **only this project's stack**, never a sibling
stack or a shared resource. Two coexisting projects can each `down` independently.

### Host-port collision preflight (shared mode only)

Networks and the names bubble gives containers are per-project-unique, but **published host
ports are a shared resource** inside the one shared VM, and so is a `container_name` set in a
compose file. So before a `compose up` in the shared VM,
bubble runs a host-port collision preflight (`preflightSharedPortCollision` in
`internal/vm/compose.go`). It reads the compose file's desired published host ports,
enumerates the ports already published by other running stacks in the shared VM, and if
this stack would bind a port a sibling already holds, it fails early with a message that
names **both** the conflicting host port and the sibling stack holding it:

```
bubble: error: host port <N> is already published by sibling stack "<proj>" in the
shared VM — stop it (bubble compose down in that project) or change this stack's
published port before retrying
```

A second preflight (`preflightSharedNameCollision`) does the same for `container_name`. If any
container in the shared VM, running or stopped, already has a name this stack sets and does not
belong to this project's stack, `compose up` refuses before starting anything:

```
bubble: error: container_name "<name>" is already used in the shared VM by compose stack
"<proj>" of another project. ...
```

Remove or rename `container_name` in one of the compose files, or run `bubble compose down` in
the other project first.

These preflights run **only** in shared mode — a per-project VM has no siblings, so
there is no enumeration cost added to per-project compose.

## Stale-bridge friction and its context-aware remediation

Sometimes a previous `compose down` leaves a **stale CNI bridge** behind that blocks
recreating the project network on the next `up`. bubble detects this case
(`isStaleBridgeError`) and — importantly — gives you **context-aware** remediation,
because the right fix differs between shared and per-project mode
(`internal/vm/compose.go`):

- **Shared-bound project** — the fix must not nuke the whole shared VM, so bubble tells
  you to remove just this project's network or bring its stack down:

  ```
  bubble: error: the project network could not be recreated after a previous down left
  a stale bridge — run 'bubble compose down' for this project (or 'sudo nerdctl network
  rm <proj>_default' inside the shared VM bubble-shared) and retry; leave the shared VM
  itself running
  ```

- **Per-project project** — here it is safe to clear the whole sandbox, so the fix is
  simpler:

  ```
  bubble: error: the project network could not be recreated after a previous down left
  a stale bridge — run 'bubble destroy' to clear it, then retry
  ```

The distinction matters: running `bubble destroy` against a shared-bound project would
not clear the shared VM's network the way you might expect, which is exactly why the
shared-mode message points at a targeted `nerdctl network rm <proj>_default` (or
`bubble compose down`) and tells you to leave the shared VM running. Both remediation
paths are message-only — bubble does not auto-clear or auto-retry; it tells you the
exact command and lets you run it.

## The `-f` gotcha (worth repeating)

The one thing that bites compose users most is that `-f` means different things per
subcommand (`internal/cli/compose.go`):

- On `up` and `down`, `-f` is `--file` (the compose file).
- On `logs`, `-f` is `--follow`, and `--file` there has **no** short form.
- On `ps` and `restart`, there is only `--file` (no `-f`).

Same letter, different meaning — check the subcommand before reaching for `-f`.

---

*For the runtime layering behind this (Host -> Lima VM -> gVisor -> CNI network), see
[architecture.md](architecture.md). For recovery steps keyed to bubble's real error
strings, see [troubleshooting.md](troubleshooting.md).*
