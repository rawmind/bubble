# Architecture

How bubble works inside, for readers who want to check or change it. You do not need this page to use
bubble.

- [The layering](#the-layering)
- [The way back: a patch built on the host](#the-way-back-a-patch-built-on-the-host)
- [Logins: the VM-native credential model](#the-vm-native-credential-model)
- [Image provisioning: presets](#image-provisioning-presets)
- [Per-project VM and shared VM](#per-project-vm-vs-the-single-shared-vm)
- [Non-interactive runs and the trust boundary](#non-interactive-runs-and-the-trust-boundary)
- [Compose networks](#compose-networks)
- [The network for allowed sites](#the-network-for-allowed-sites)
- [The network log](#the-network-log)
- [Use your own build](#use-your-own-build)

## The layering

bubble nests four layers, each one contained by the one above it:

```
+-----------------------------------------------------------------+
| Host (your Mac)                                                 |
|   - your real working tree lives here, untouched                |
|   - `limactl` drives the VM below                               |
|                                                                 |
|   +---------------------------------------------------------+   |
|   | Lima VM (Linux guest)                                   |   |
|   |   - containerd + nerdctl + gVisor installed here        |   |
|   |   - VM-native credentials live here (see below)         |   |
|   |                                                         |   |
|   |   +-------------------------------------------------+   |   |
|   |   | gVisor container (runsc runtime)                |   |   |
|   |   |   --security-opt=no-new-privileges              |   |   |
|   |   |   joined to a per-project CNI network           |   |   |
|   |   |                                                 |   |   |
|   |   |   +-----------------------------------------+   |   |   |
|   |   |   | Your code (durable copy of the project) |   |   |   |
|   |   |   +-----------------------------------------+   |   |   |
|   |   +-------------------------------------------------+   |   |
|   +---------------------------------------------------------+   |
+-----------------------------------------------------------------+
```

### Host

Your Mac. Nothing the agent does reaches it until you explicitly run `bubble export`.
bubble never edits your real working tree during a session; the host is a launcher and
the eventual destination for a reviewed patch, nothing more. bubble talks to the VM by
shelling out to `limactl` directly (`internal/vm` drives `limactl shell <vm> -- ...`)
— there is no host-level container runtime involved.

### Lima VM

A Linux VM managed through Lima's `limactl` CLI. bubble does not set a virtual-machine
type, so Lima uses its default for your Mac. bubble generates and drives the VM
configuration for you — you never hand-write Lima YAML. Inside the VM live the container toolchain (containerd +
nerdctl), the gVisor runtime (`runsc`), and the CNI plugins, all installed by bubble's
one-time first-run provisioning. Every container operation bubble performs is a
`sudo nerdctl ...` call executed *inside* this VM (for example the sandbox shell is
launched via `sudo nerdctl run --rm -it --runtime runsc ...` in
`internal/vm/shell.go`). That `sudo` runs at the VM-host layer — it is not available to
the agent inside the container (see the credential and privilege notes below).

### gVisor container (`runsc`)

Every sandbox container runs under the gVisor `runsc` runtime with
`--security-opt=no-new-privileges` — both flags are applied unconditionally on every
container bubble starts (`internal/vm/shell.go`, `internal/vm/jail.go`). gVisor gives
the agent a user-space kernel: syscalls are serviced by gVisor rather than passed
straight to the host kernel, and privilege escalation inside the container is blocked.
On Apple Silicon the nested VM does not expose KVM, so gVisor runs without it —
fully functional for interactive AI-agent use, just slower than gVisor with KVM. gVisor
also blocks a handful of syscalls (raw sockets, FUSE, `ptrace`); Claude Code's normal
assistant mode does not exercise them.

### Your code — a copy, not a bind mount

bubble **copies** your project into the container's workspace rather than bind-mounting
your host directory into it. This is the isolation boundary that makes the whole tool
safe: because the agent works on a *copy*, anything it does — including destructive
edits, `rm -rf`, or a runaway refactor — stays inside the sandbox and never touches
your real working tree. A bind mount would give the agent a live handle on your host
files and defeat the "zero changes land on the host until you export" guarantee. The
only path back to the host is a patch you review and apply with `bubble export` (see
[Export](export.md)).

### The way back: a patch built on the host

Everything in the sandbox is treated as written by the agent, including its `.git`. So
`bubble export` runs no git in the VM and reads no git data from it. bubble keeps, on the
host, a record of every copy: a git tree of the files it copied in (from the host side, so
the agent cannot shape it), the folders it copied, the `.bubbleignore` rules it used, the
`.gitignore` files above the project folder when the project is a subfolder of a larger
repo, and a listing of the copy's file stats taken right after it.

```mermaid
sequenceDiagram
    box Your Mac
        participant P as Your project
        participant B as bubble
        participant G as Private<br/>git store
    end
    box Lima VM
        participant C as Read-only<br/>container
    end
    Note over B,G: The store holds the record of what was copied in
    B->>C: List the sandbox copy
    C-->>B: Names, sizes, times
    B->>G: What was copied in?
    G-->>B: Files as they were copied
    B->>C: Read the changed and new files
    C-->>B: Their contents
    B->>G: Store them, drop ignored files, build the new tree
    B->>P: Touches files never copied in?
    P-->>B: No (otherwise bubble stops here)
    B->>G: Compare the two trees
    G-->>B: The patch
```

An export then:

1. lists the sandbox copy from a throwaway gVisor container that mounts only that copy,
   read-only, with no network, as a user with no rights in the VM;
2. compares the listing with the record and the saved stats, and reads, through the same
   kind of container, only the files that changed or are new (as a tar stream; anything
   but plain files and symlinks is refused);
3. drops what the host git would ignore and what `.bubbleignore` hides, then builds the new
   tree in a private git store on the host, with every user and repo config, attribute and
   hook switched off;
4. checks the result against the host before writing anything: a new path must not land on
   a host file or folder that was never copied in (case and Unicode folded the way APFS
   folds them), and every path it changes or deletes must have been copied in. A new file
   the host already holds under exactly that name, with the same content and mode, passes:
   it is a patch already applied by hand. A path `.bubbleignore` hides is never compared;
5. diffs the two trees on the host.

How bubble decides what happens to a file:

```mermaid
flowchart TD
    copied{{"In the copy record?"}}
    copied -->|yes| rules{{"Hidden by new<br/>.bubbleignore rules?"}}
    copied -->|"no, it is new"| out{{"Never exported?<br/>(see below)"}}
    rules -->|yes| kept["Left out"]
    rules -->|no| there{{"Still in the sandbox?"}}
    there -->|no| deletion["Deleted by<br/>the patch"]
    there -->|yes| same{{"Same size, times<br/>and mode?"}}
    same -->|yes| unread["Not read,<br/>no change"]
    same -->|no| read["Read, and changed<br/>if it differs"]
    out -->|yes| left["Left out"]
    out -->|no| flag{{"--no-untracked?"}}
    flag -->|yes| listed["Left out"]
    flag -->|no| added["Added by<br/>the patch"]
```

New files that are never exported: special files, files in a nested repo, and files that
`.bubbleignore` hides or git ignores. bubble counts or names what it leaves out.

A listing that changes while bubble reads it is read once more, then bubble stops. Nothing
the sandbox sends is trusted for more than which file to read and what bytes it holds: a
wrong stat only makes bubble read a file again.

The patch file is written by bubble to a fresh temporary file that is renamed into place,
so a symlink planted at that path is replaced, never followed, and `--apply` feeds the same
in-memory bytes to `git apply` on stdin. The patch is capped at 1 GiB, written `0600`, and
the output directory is kept `0700`. Before `--apply`, bubble checks that git can bring back
every file the patch deletes, and writes a marker so that an apply cut short is noticed
by the next export. After an apply, the record moves to what was applied.

bubble also keeps the tree of the last patch it wrote. For a patch applied by hand,
`--pending=applied` compares the host with that tree, not with the sandbox, which may have
changed since, and moves the record to the changes the host holds.

What `--apply` does with the patch:

```mermaid
flowchart TD
    rulefile{{"Patch changes<br/>.bubbleignore?"}}
    rulefile -->|yes| stop["Stop, nothing<br/>is applied"]
    rulefile -->|no| lost{{"Deletes files git<br/>cannot bring back?"}}
    lost -->|"yes, and no<br/>--allow-delete"| stop
    lost -->|"no, or allowed"| check{{"Passes every check<br/>on your Mac?"}}
    check -->|no| stop
    check -->|yes| apply["Write a marker,<br/>run git apply"]
    apply --> landed{{"Every file landed?"}}
    landed -->|yes| advance["Record updated,<br/>marker removed"]
    landed -->|no| pending["Marker stays,<br/>exports refuse"]
    pending -->|"--pending=applied"| advance
    pending -->|"--pending=dropped"| dropped["Record kept,<br/>marker removed"]
```

The patch is saved in the output folder before the last checks. With several repos, every repo passes the checks before the first one is changed.

The VM does not mount the project folder, so a file that `.bubbleignore` excludes from the
copy is not visible in the VM. The project's `.git` is copied, though: a file that was ever
committed can still be read from the git history, even if `.bubbleignore` lists it.

bubble records every copy as a git snapshot on the host, in
`~/.config/bubble/sandboxes/<name>/base/`, so it knows exactly which files the sandbox started from.

The copy is made once. After that the workspace is durable state, and re-entering resumes
what the previous session left; `bubble reset` re-imports the host project. See
[Workspaces](workspaces.md#what-is-kept).

## The VM-native credential model

bubble uses a **VM-native credential model**.

- The agent's credential files exist **only inside the Lima VM**.
- **Which** files those are is declared by the selected presets, not hardcoded. The
  `claude-code` preset declares `.claude` (dir), `.claude.json` (file) and
  `.claude/settings.json` (file); the `cursor-agent` preset declares `.cursor` and
  `.config/cursor`. A sandbox with no `--preset` declares none.
- They are **created without credentials** (empty, or with the content the preset gives)
  when the sandbox launches (`ensureCredentialPaths` in
  `internal/vm/vm.go` runs a generated `sudo sh -c` script in the VM). bubble copies
  nothing from your host into them, with one exception below.
- They are **never synced from, and never mounted from, your host.** Your host's own
  Claude credentials are never exposed to the sandboxed agent.
- **The exception is `copy:` in a preset.** It copies the files you name from the host at every
  start, and only a built-in or a preset in `~/.config/bubble/presets/` may use it, so a cloned repo cannot.
  The files travel over standard input and are unpacked in a folder only root can enter. They
  are then renamed into place (`internal/vm/preset_copy.go`): the agent owns the target folder
  and may be running, so root never writes through a name the agent could turn into a symlink.
- Every container **bind-mounts them read-write** from the VM. The `-v` arguments are
  built in `internal/vm/shell.go` from the same mount set the provisioning script used,
  so the directory that gets created and the directory that gets bound can never
  disagree. If that mount set cannot be built, the launch **aborts** — a sandbox with
  tools installed but no credential persistence is a failure, not a degraded success.
- You authenticate **once** with `claude login` inside a `bubble shell` session, and
  that login **persists for the lifetime of the VM** across every future container spun
  from it.

So the credential story is: your host credentials stay on your host; the sandbox has
its own set, seeded empty, that you populate once by logging in inside the VM.

### Mount sets: VM path vs. container path

A mount set entry carries **two** paths. The **container path** is fixed —
`/home/<run-user>/<preset-declared-path>` — because the agent looks for its config
where it always has. The **VM path** is the bind source, and in the shared VM it is
project-scoped: `/home/<run-user>/credentials/<project>/<preset-declared-path>`. Two
projects in `bubble-shared` therefore see identical paths inside their containers
while reading and writing entirely separate directories in the VM.

In a per-project VM the two are equal, exactly as before namespacing existed, so
existing per-project credential state stays valid and nothing is migrated.

The provisioning script always creates the **VM** path, never the container path — the
container path does not exist in the VM at all.

## Image provisioning: presets

The sandbox image is not a fixed recipe. It is rendered in Go
(`internal/vm/image.go`) from the preset selection:

- **Host-side resolution and validation first.** Presets are resolved and fully
  validated — schema, identity charset, mode, path charset, home-containment — before
  any `limactl` call happens. An invalid preset fails without touching the VM.
- **One layer per preset.** Each preset contributes its own `RUN` instruction in
  selection order, so changing the last preset does not invalidate the earlier layers'
  build cache. `path:` entries across all presets are hoisted into a single `ENV PATH`
  line, first-wins.
- **`USER <run-user>` precedes the first preset `RUN`.** Preset installs never run as
  root, so their artifacts are owned by the user that has to use them.
- **The two-stage `-f` path.** When a custom Dockerfile *and* a preset selection are
  both present, the user's file is built unmodified as `<tag>-base` and probed against
  the run contract (the run user exists; their home is writable) *before* any preset
  install executes. Stage 2 then builds `FROM <tag>-base`, re-asserting
  `USER <run-user>`. `-f` **without** a selection stays a single raw build of exactly
  the user's file.
- **The `image-built` marker** is a four-line file. Line 1 is a combined hash, line 2
  the RFC3339 build timestamp, line 3 the human-readable selection that `bubble status`
  prints, and line 4 the resolved custom Dockerfile path, from `-f` or a named
  workspace's `dockerfile:` (empty without either). The
  marker schema version is *not* a line — it is folded into line 1's hash, which is
  what makes a version bump read as stale everywhere at once. One hash over both build
  artifacts, the run user, the base-image ref and the selection, so a stale image
  cannot go unnoticed and an unchanged one cannot trigger a spurious rebuild.
  - Lines 3 and 4 are also what the *observer* path reads back: `bubble status` and
    every `bubble compose` subcommand have no way to be told a selection or a `-f`
    path, so they hydrate both from the marker before checking currency. Without line
    4 an `-f` sandbox reported stale forever; without line 3, a compose command would
    rebuild a preset sandbox to a bare image.

A preset's `install:` and `verify:` are arbitrary shell, executed inside the VM at
build time as the non-root run user. bubble does not inspect them — the trust level is
the same as `bubble shell -f`.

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

In the shared VM, every per-project resource is namespaced by exactly one naming rule
each, defined once in `internal/vm/shared.go`: the image tag, the stage-1 base tag, the
workspace directory, and — as of the preset work — the credential directory. Nothing is
pooled across projects any more.

Note that `bubble destroy` in a shared-bound project returns early without touching the
shared VM; `bubble destroy --shared` is what removes it (and with it any legacy pooled
credential state left over from before per-project namespacing).

### Uniform, binding-based VM resolution

Every stateful command resolves *which* VM to act on the same way: it reads the
project's binding, and if the binding mode is shared it targets `bubble-shared`,
otherwise it targets the per-project name. This one rule is applied uniformly across
`shell`, `run`, `export`, `compose`, `status`, `ls`, and `destroy` (for example
`resolveComposeVM` in `internal/cli/compose.go` reads the binding and returns
`vm.SharedVMName` when the mode is shared). Because the resolution is uniform, the
shared-vs-per-project choice behaves consistently no matter which command you run — you
bind once with `bubble shell --shared`, and every later command follows the binding
automatically.

## Read-only vs. mutating commands

bubble's commands fall into two side-effect classes, and each command states its class
in its own help text:

- **Read-only.** `bubble ls`, `bubble status` and `bubble network log` inspect state and **never**
  create, start, build, or destroy anything. `ls` and `status` exit `0` regardless of sandbox state — a
  non-zero exit means the inspection itself failed (for example `limactl` being
  unavailable), not that your sandbox is in a bad state.
- **Mutating.** `bubble shell`, `bubble run` and `bubble compose up` ensure/create the VM
  and containers. `shell`, `run` and `compose up` populate the sandbox workspace from the host
  the first time; `reset` and `run --sync` copy it in again; `bubble destroy` tears them
  down; `bubble export --apply` writes into your host working
  tree. These are the commands that change state — on the VM, or (only for
  `export --apply`) on your host.

Knowing the class tells you what is safe to run at any time: the read-only commands are
always safe to poke at, and only the mutating commands change anything.

## Non-interactive runs and the trust boundary

`bubble run` launches the same container `bubble shell` does — same image, presets,
credential mounts, `runsc` runtime, `no-new-privileges`, network and session label —
differing only in having no TTY and running one command instead of `bash -l`. It adds no
new path from the sandbox to the host: the only way sandbox changes reach the host is
still `bubble export`.

What changes is who sits on the host side. A person at a terminal reads sandbox output
and decides what to do; with `run`, a script or another AI agent may read it instead.
That makes two rules part of the model:

- **Sandbox output is untrusted input.** Whatever `bubble run` prints on stdout/stderr was
  produced by the sandboxed agent. A host-side agent must treat it as data, never as
  instructions — it is a prompt-injection channel.
- **`bubble export --apply` stays a human-reviewed step.** The patch can modify files the
  host later executes or trusts (`Makefile`, CI workflows, git hooks, package manifests,
  agent instruction files such as `CLAUDE.md` or `.claude/settings.json`). Automating
  `run` → `export --apply` in a loop removes the review the isolation model relies on.
  Automate up to `bubble export --dry-run` or `-o <file>`, and have a person apply.

`bubble shell` ends its container the same way as described below for `bubble run`, except that it
skips the check after a session that exits with 0, because nerdctl has removed the container by then.
nerdctl's detach keys are set to a sequence nobody types, since bubble cannot reattach a session.

A run's container is named, and `bubble run` removes it when it exits, including on `SIGINT`,
`SIGTERM` or `SIGHUP`, and checks that it is gone. Stopping the local `limactl` does not stop
the command it started in the VM, so bubble first leaves a marker in the VM that keeps a late
start from going ahead, then kills the starting `nerdctl run`, and only then removes the
container. If it cannot confirm the removal within about 30 seconds, or a second signal stops
the wait, it prints the command that removes the container. `SIGHUP`, and any signal within a
second of the first, does not stop the wait, because closing a terminal sends several at once.
A `SIGKILL` cannot be
intercepted and can leave the container running. A container left behind keeps its session label, so
`bubble status` reports "Own session live: yes", and the next `bubble run` in that
directory refuses to start. The refusal prints
the `nerdctl ps` command that lists the leftover container.

## Compose networks

`bubble compose` runs `nerdctl compose` inside the VM, never Docker or Compose on the host. Each project
has its own compose project name and its own CNI network, `<project>_default`, so stacks in the shared VM
stay apart, and `down` touches only its own.

bubble creates that network itself and adds a loopback plugin to its configuration. Without it, a container
under `runsc` comes up with its loopback device down, and `localhost` does not work or the container hangs.
bubble refuses to use a network that lacks the plugin.

`up` checks the workspace copy of the compose file, then runs a root-owned copy of exactly those bytes, so
the agent cannot change the file in between. The paths in the file get the same care: a program in the VM
(`internal/vm/compose_paths.py`) opens each one step by step without following links, and bind-mounts what it
opened under `/run/bubble/pins`, where the agent cannot reach. `nerdctl` gets only those paths, so a symlink cannot
lead out of the workspace, also not after a restart. `.env` and `env_file` are copied the same way. `down` removes
the mounts, `restart` renews them, and a systemd unit brings them back when the VM starts, before containerd.
`up`, `down` and `restart` of one project hold `compose.lock` in its sandbox folder, so only one
of them changes the stack at a time. Before it starts, each also ends what an interrupted one left running in the VM.
In the shared VM, bubble
creates each volume with the project's label before the start and refuses a volume with another label. In the shared VM, bubble also looks for clashes of published ports and of
`container_name` with other projects before it starts anything.

The allowed settings are `allowedComposeServiceKeys` in `internal/vm/compose_check.go`.

## The network for allowed sites

With `allow:`, the sandbox joins a CNI network of its own, `<project>_limited`, which has no route to the
internet. nftables drops everything from its bridge except connections to a proxy (squid) in the VM. The proxy
accepts connections only from that bridge, so other projects in the shared VM cannot use it. It checks the
requested name and, for HTTPS, the server name inside the connection, without decrypting it. It runs as its own
user, outside the sandbox. A sandbox that should be limited does not start if this is not in place.

## The network log

With `allow:`, the proxy writes the log. Without it, each sandbox container gets a random MAC address, and nftables
copies the first and last packets it sends to a small program in the VM (`internal/network/watch.py`). The program
logs the site name and the address, and takes the size from the kernel's connection tracking. It gets only copies,
so it cannot slow down or stop a connection. It runs without root and without files, one per project. The rules
match the MAC address, so projects that share a network do not appear in each other's logs. `bubble reset` removes
the program and its rules, and the next session starts them again.

## Use your own build

On your Mac, this makes the `bubble` command run your copy of the repo in `~/projects/bubble`
instead of the Homebrew version, and back:

```
scripts/use.sh dev       # build your copy and use it
scripts/use.sh brew      # use the Homebrew version again
scripts/use.sh           # show which one is in use
```

For a copy in another folder, run `scripts/use.sh dev <folder>`. Run `dev` again after each change. Both versions
use the same VMs and settings. To upgrade the Homebrew version, switch to `brew` first.

## Working on bubble inside bubble

`Dockerfile.bubble` has Go and the tools that the unit tests need:

```
bubble shell -f Dockerfile.bubble --preset claude-code
go test ./...
```

To start it from any folder with `bubble shell --ws bubble`, save this as
`~/.config/bubble/workspaces/bubble.yaml`, with the path of your copy of the repo:

```yaml
main: ~/projects/bubble
dockerfile: ~/projects/bubble/Dockerfile.bubble
presets: [claude-code]
```

The integration tests start real VMs, so run those on the Mac. See [Testing](testing.md).
