# Changelog

All notable changes to bubble are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.7.1] - 2026-12-31

### Changed

- `bubble compose up`, `down` and `restart` of the same project no longer change the stack at the same time: the
  second one waits, for up to an hour. While the first is still checking the VM, the second stops with an error, as
  before. To stop a stack that is still starting, press Ctrl-C in the `up`, then run `bubble compose down`, which
  also ends what the `up` left running in the VM.
- If a `bubble compose` command is interrupted or stops waiting after 8 minutes, for example during a large download,
  the next `up`, `down` or `restart` ends what is left of it in the VM instead of letting it finish.

### Fixed

- `bubble compose down` during a `bubble compose up` could leave a service with an empty folder in place of one it
  mounts, while `up` reported success. If an interrupted command still leaves a service like that, `up` and
  `restart` now say so and name the service.
- `bubble compose up` failed if bubble's list of mounted folders in the VM was damaged, for example after the VM
  stopped suddenly. It now writes a new list, and `restart` tells you
  to run `down` and `up`.
- The first `bubble compose up` of two projects in the shared VM could fail if both ran at the same time.
- An `env_file` with `required: False` or `FALSE` was treated as required.
- `bubble workspaces ls` now shows `needs --shared` for a project that uses the shared VM when the file lacks
  `shared: true`. It showed `ok`, although the workspace starts only with `--shared`.
- `bubble workspaces ls` hung if `dockerfile:` named a pipe. bubble now refuses a Dockerfile that is not a regular
  file, also with `-f`.
- The docs now say what `bubble compose` refuses to mount, how large an `env_file` may be, and when `restart` refuses
  the whole project. See [what a compose file can use](docs/compose-networking.md#what-a-compose-file-can-use).

## [0.7.0] - 2026-12-31

### Added

- `allow:` in a workspace file limits the sandbox to the sites you list, such as `github.com` or
  `"*.npmjs.org"`. Everything else is blocked, including DNS and direct connections. See
  [Allowed sites](docs/workspaces.md#allowed-sites) for what it does not cover.
- `bubble network log` lists the sites that the sandbox connected to, which were blocked, and how much was sent
  and received. Every session is logged, with or without `allow:`; `BUBBLE_NETWORK_LOG=off` turns the log off for
  sessions without `allow:`. See [Commands](docs/commands.md#bubble-network-log).
- `bubble workspaces create <name>` saves your setup as a named workspace, so you no longer write the file by
  hand. It takes the options of `bubble shell` and, if the project already has a sandbox, its repos, its shared
  VM and the presets and Dockerfile of its last image build. `bubble workspaces edit <name>` opens the file
  in your editor and checks it afterwards, and `bubble workspaces ls` lists your workspaces and says which files
  are not valid. See [Save your setup](docs/workspaces.md#save-your-setup).

### Changed

- If another command is already building the image of the same sandbox, bubble now says so and waits for it, for up
  to 75 minutes. While another command sets up the shared VM, it waits for up to 2 hours instead of 1.

### Security

- `bubble compose`: a service or the agent could swap a mounted folder for a symlink after bubble had checked it,
  and so reach files elsewhere in the VM, including other projects in the shared VM. Services now get exactly
  what bubble checked. **Run `bubble compose up` once for each stack that is already running,** without naming a
  service. Until then its services stay exposed, and `bubble compose restart` refuses those that mount such a
  folder. Named volumes are kept.
- `bubble compose` in the shared VM: a compose file could use the volumes of another project through `name:` or
  `external: true`. bubble now refuses volumes that the project did not create itself.

### Fixed

- After an image build was interrupted or took too long, it could go on in the VM and later replace the image
  of a newer build. bubble now stops such a build before it starts another, and builds the image again if the
  last build did not finish.
- An image build step may now take 30 minutes instead of 8.
- The handoff skill described a mount of your project, saved presets and an export error that no longer exist.
  If you use it, install it again as described in [Claude Code](docs/claude-code.md).

## [0.6.1] - 2026-12-30

### Changed

- `bubble compose --help` now explains how to start, with examples, what `-f` means for each command, and
  that `down -v` deletes data.

## [0.6.0] - 2026-12-29

### Added

- A named workspace can set its own Dockerfile with `dockerfile:`, so `bubble shell --ws <name>` no longer
  needs `-f`. See [Save your setup](docs/workspaces.md#save-your-setup).

## [0.5.5] - 2026-12-28

### Changed

- **Documentation.** The README is now a short introduction. Everything else has a page of its own in
  [docs](docs/README.md).

### Fixed

- `bubble --help` no longer says that bubble mounts your host credentials. It never did.

## [0.5.4] - 2026-12-28

### Fixed

- **A session that used too much memory could take down its VM.** Linux then killed programs the VM
  needs, and sessions froze or ended without a reason. All sessions and `bubble compose` services in a
  VM now share a limit that keeps a tenth of the memory, at least 1 GiB, for the VM. Over it, programs
  in the sandbox are stopped, or the whole session ends. A session stuck without memory is ended after
  some seconds. See [Memory](docs/workspaces.md#memory). End sessions and stacks that are
  already running and start them again to put them under the limit.
- When a session ends, bubble turns off terminal modes that a killed program left on. Before, keys
  such as Ctrl-W could print codes like `9;5u` in your shell.

## [0.5.3] - 2026-12-28

### Changed

- **License.** bubble is now open source under the Apache License 2.0. Companies of any size can
  use it for free. Versions up to 0.5.2 were released under the Bubble Small Business License
  1.0.0.

## [0.5.2] - 2026-12-28

### Added

- A built-in `python-310` preset: adds `python3.10`, `uv` and `uvx` to the sandbox.
- A built-in `zsh` preset: `bubble shell --preset zsh` opens zsh with a ready-made `.zshrc` and a
  🫧 prompt, and keeps the command history between sessions. `bubble run` still uses bash.

### Changed

- The bash prompt in a sandbox starts with 🫧, and so does the prompt of an `sh` you start from it,
  so that you can tell them from a shell on your Mac. An image built from your own Dockerfile
  (`-f`) keeps its bash prompt.
- With the built-in `claude-code` preset, `claude` typed in a sandbox shell runs with
  `--dangerously-skip-permissions`. Type `command claude` to get the permission prompts.
  `bubble run -- claude` does not change.

## [0.5.1] - 2026-12-26

### Fixed

- A copy that goes on in the VM after bubble was killed can no longer delete or overwrite work of
  the next session. Before bubble copies a repo in, it stops an earlier copy into the same folder.

## [0.5.0] - 2026-12-26

### Added

- Named workspaces: `bubble shell --ws <name>` and `bubble run --ws <name>` start the main repo,
  other repos and presets listed in `~/.config/bubble/workspaces/<name>.yaml`, from any
  folder. `export`, `status`, `reset`, `repo`, `compose` and `destroy` take `--ws <name>` too,
  and `status` and `ls` show the name.

### Changed

- A repo that holds bubble's settings, or is inside them, can no longer be added, with `--with`
  or in a workspace file: the sandbox could read them, and an exported patch could change your
  workspaces and presets. If a sandbox already has such a repo, it does not start and
  `bubble export --apply` refuses, until you remove the repo with `bubble repo rm <name>`.

### Fixed

- A new sandbox no longer says that it is rebuilding its image after an update.

## [0.4.0] - 2026-12-26

**Sandboxes set up by bubble 0.3.x or older cannot be exported by this version.** Before you
update, run `bubble export` with the old bubble in every project whose sandbox holds work, and
apply or keep the patch. After updating, run `bubble reset` in each project (or
`bubble run --sync`); it copies the project in again and discards every sandbox change you
have not exported. `bubble shell` warns on a sandbox that still needs this.

### Changed

- `bubble export` builds the patch on the host. It compares the sandbox with a record of what
  was copied in, reads only the files that changed through a read-only gVisor container, and
  runs git only on the host, in a private store with every config, attribute and hook off.
  Nothing in the sandbox's `.git` is used, and no sandbox code runs during an export.
- A commit on the host since the copy no longer blocks an export; bubble notes it.
- New files the host git ignores, files `.bubbleignore` hides (as copied or as it is now),
  nested `.git` folders and special files are left out of the patch and counted or named.
- `--no-untracked` leaves out every file that was not copied in, and lists them. A new file
  the agent committed in the sandbox is left out too.
- The first copy of a repo takes a little longer and keeps a record on the host, in
  `~/.config/bubble/sandboxes/<name>/base/`.
- A new VM's disk can grow to at most 20 GiB for the shared VM (was 60) and 10 GiB for a
  project VM (was 20). An existing VM keeps its size. If a VM runs out of space, run
  `limactl stop <vm>`, then `limactl edit <vm> --disk <GiB>`; a disk can grow but not shrink.

### Added

- A built-in `github-cli` preset: the agent can work with issues and pull requests through `gh`,
  with a token made for the sandbox.
- A built-in `git-ssh` preset: the agent can push to GitHub and sign commits with SSH keys
  made for the sandbox.
- A preset in `~/.config/bubble/presets/` can copy files from your Mac into the sandbox at every
  start with `copy:`, for example an SSH key made for the sandbox. Presets in a project may not.
- `bubble export` refuses a patch that could touch a host file that was never copied in: a new
  path that lands, ignoring case, on a file or folder `.bubbleignore` hid, or two sandbox names
  that are the same file on the Mac.
- `bubble export --apply` stops before deleting a file git cannot bring back on the host, and
  names it; `--allow-delete` applies anyway.
- An apply that fails part way leaves a marker, says per file what the host holds, and every
  export refuses until `bubble export --pending=applied` or `--pending=dropped` settles it.
- After an apply, the next export starts from what was applied.
- A patch that adds, changes or deletes `.bubbleignore` gets a warning on every export, and
  `bubble export --apply` refuses it: review it with `bubble export -o <file>` and apply it
  with `git apply` by hand.
- `bubble export --pending=applied` also records a patch you applied yourself with `git apply`,
  so the next export starts from it.
- When the project is a subfolder of a larger git repo, the `.gitignore` files above it
  decide which new files stay out of the patch, as they do for the copy.

### Removed

- `bubble export --apply --merge` is not available in this version; write the patch with `-o`
  and run `git apply --3way` yourself.

## [0.3.1] - 2026-12-24

### Changed

- A new VM gets 30% of the host's memory instead of 90%, so the rest of the Mac keeps room to
  work. CPUs stay at 90%. An existing VM keeps its size; to shrink it, run `limactl stop <vm>`,
  then `limactl edit <vm> --memory <GiB>`.

## [0.3.0] - 2026-12-24

### Added

- Homebrew: `brew install rawmind/tap/bubble` builds bubble from source and installs Lima.
- `--preset <name>` also finds presets by name in the current folder and in
  `~/.config/bubble/presets/`, in that order, before the built-ins. A file in the current folder
  may not replace a built-in or one of your presets there; select it by path to use it.
- `bubble presets ls` lists the presets `--preset <name>` can find, and says for each one whether
  `--preset` uses it or why not. Tab completes `--preset` names on `shell` and `run`, leaving out
  presets in the current folder.
- `bubble shell --with <path>[=<name>]` and `bubble run --with ...` copy other git repos into
  the workspace, read-only, at `~/bubble/<name>`. Each repo uses its own `.bubbleignore`. The
  list is kept on the host and used at every start. `bubble repo ls` and `bubble repo rm`
  show and change it; `bubble reset --repo <name>` copies one repo in again. `bubble status`
  lists the repos.
- `--with <path>:rw` adds a writable repo, and `:rw` or `:ro` on a repo already added changes
  its mode. `bubble export` then writes `<name>.patch` per writable repo, each relative to its
  own host commit, and writes nothing if one of them does not fit. `bubble export --repo
  <name>` exports one repo; `--apply` checks every patch before it changes any host repo.
  Going read-only, `bubble repo rm` and `bubble reset --repo` protect a writable repo's
  unexported changes. The `bubble-handoff` skill refuses a workspace with a writable added
  repo.
- `bubble reset` clears the sandbox workspace and copies the host project in again. It asks
  for confirmation unless given `--force` (`-y`), and refuses while a session, compose stack
  or export for the project is live.

### Changed

- Every copy of the host project into the sandbox is recorded on the host as a git snapshot, in
  `~/.config/bubble/sandboxes/<name>/base/`. bubble needs `git` on the host for this. If files
  change on the host during the copy, bubble copies again; if they change again, it stops and
  names them.
- Preset files larger than 1 MiB are refused.
- **The project is at `~/bubble/<name>` in the sandbox, not at `~/bubble`.** `<name>` is the
  host folder's name; `--as <name>` sets another. Shells and commands start there, and
  `$BUBBLE_DIR` points there. Scripts or agent instructions that use `~/bubble` as the project
  folder must change. A project whose folder name has characters other than letters, digits,
  `.`, `_` and `-`, or starts with `.`, `_` or `-`, needs `--as <name>` once. The workspace's
  files stay where they are in the VM, so nothing is copied again.
- bubble's exit codes now tell its own failures apart from the command it runs. `bubble run` and
  `bubble shell` still exit with the command's code. A failure or refusal of bubble itself exits with
  125, as `docker run` does, instead of 1. Interrupted by Ctrl-C it exits with 130, by `SIGTERM` with
  143, and when the terminal closes with 129.
- **The sandbox workspace persists between sessions.** `bubble shell`, `bubble run`
  and `bubble compose up` copy the host project in on first use only, then resume the
  workspace. A sandbox created by an older bubble gets one more copy on its next entry, announced on stderr.
- Resuming a workspace prints a note when the host project has moved to another commit since
  the workspace was copied.
- **`bubble run` no longer copies the host project in every time.** Scripts that rely on it
  to pick up host changes must pass the new `--sync` flag, which discards unexported
  sandbox changes and refuses while a session, compose stack or export is live.
- The `bubble-handoff` skill uses `--sync`. Reinstall it with `skills/claude/install.sh`: an
  older installed copy would hand off a stale workspace.
- Several `bubble shell` sessions can now run in one project at the same time.
- **Compose services run under gVisor** with `no-new-privileges`, like the agent's container.
  Run `bubble compose down`, then `bubble compose up`, for stacks an older bubble started.
- **Some compose files stop working.** `bubble compose up` refuses service settings that are
  not on an allowed list (for example `privileged`, `cap_add`, `devices`, `network_mode`,
  `extends`, `secrets`), labels reserved for the container runtime, explicit YAML tags,
  top-level `include`, `secrets` and `configs`, `driver_opts`, and variables in volumes, `env_file` and `ports`. Write those values out.
- `bubble compose up` refuses one-letter volume names, volume paths that contain a colon,
  and `..` in volume and `env_file` paths, because nerdctl can read them differently.
- `bubble compose up` refuses bind mounts and `env_file` paths that a symlink takes outside
  the workspace.
- `bubble compose down`, `logs`, `ps` and `restart` work from the stack's containers and no
  longer read the compose file. `down -v` deletes the volumes the stack created, and never
  another project's.
- `bubble compose up` refuses to start when the sandbox's compose file differs from the
  host's. Its `--no-sync` flag, which would have skipped that check, is gone.
- `bubble status` shows the workspace state, and `--log` covers every live session.
- bubble no longer waits without an end when Lima or the sandbox VM stops answering. If the VM does
  not answer at the start of a command, bubble says so after 15 seconds, gives up after a minute, and
  prints how to restart the VM and keep the workspace. Later steps end after 8 minutes. Waiting for another command that sets up the shared VM is announced
  and ends after an hour.
- When Lima gets stuck while it starts a VM, bubble no longer waits for up to an hour. If the
  start takes longer than a minute, bubble asks the VM itself, and goes on once the VM has been ready
  for 30 seconds.
- Log lines from the sandbox VM are no longer read as part of its answers when bubble checks the VM's
  setup, live sessions and networks. A stray line could make a command fail or make
  `bubble destroy --shared` refuse.
- A stray log line during an image build no longer ends up in the saved sandbox user ID, which made
  every later start fail with "malformed cached sandbox user UID/GID". A sandbox that already has this
  problem repairs itself: the next `bubble shell` or `bubble run` rebuilds its image.
- Two `bubble run` commands started at almost the same time no longer both use the workspace, and
  `bubble reset` or `bubble run --sync` no longer replaces the files of a session that is still
  opening, or of a compose stack that is still starting. A `bubble run` started while
  `bubble compose up` is still starting the stack is refused. A shell opened during such a copy waits for it.
- Closing the terminal of a `bubble shell` session, or stopping it with `SIGTERM` or `SIGHUP`, no
  longer leaves its container running in the VM. bubble removes it and checks that it is gone.
  Ctrl-P Ctrl-Q no longer detaches a session, which also left its container running.
- Interrupting `bubble run` while its container is still starting no longer leaves the container
  running. bubble now checks that the container is gone before it says so, prints how to
  remove it if not, waits at most about 30 seconds, and stops waiting on a later second interrupt.
- The `claude-code` preset creates `~/.claude/settings.json` with `"tui": "default"`, so Claude
  Code uses its classic view instead of fullscreen. An existing settings file is left as it is.
- **New sandbox VMs no longer mount the host project folder.** It was mounted read-only, so files
  excluded by `.bubbleignore` were still visible in the VM, outside the agent's container. A VM
  created by an older bubble keeps the mount until you recreate it with `bubble destroy` and
  `bubble shell`. `bubble destroy` deletes the workspace, the default patch file, compose
  volumes and the agent login, so first save your work with `bubble export --apply` or
  `bubble export -o <file>` (outside bubble's output directory). Export leaves out files git
  ignores and volume data; back up any you need.

### Fixed

- In the shared VM, `bubble compose up` refuses with a clear message when another project
  already uses a `container_name` this stack sets, instead of failing partway with nerdctl's
  error.
- When `bubble reset` refuses because of a session for this directory, it names the container,
  and says how to remove it if no session is open any more.
- `bubble destroy` in a project that runs in the shared VM but still has an old per-project VM
  removes only that VM. It used to delete the project's files too, including `changes.patch`
  and the lock that keeps a `reset` away from an open session.
- `bubble status` gives up after a minute when the VM stops answering partway through, instead
  of waiting up to 8 minutes for each remaining check.
- When the setup of a new VM fails, bubble stops within about a minute and shows the end of the
  setup log, instead of waiting up to an hour for Lima to give up. A download that stalls during
  setup now fails it instead of holding it open.

### Security

- `bubble export` refuses a patch that copies or renames a file, and diffs with
  `--no-renames`. Before, an agent could write a patch whose `copy from` named any host
  file, and `bubble export --apply` copied that file into the repo, from where the next
  copy-in handed it to the agent.
- Text from the sandbox in export summaries and errors is stripped of terminal escape
  sequences, and only the last diffstat line is shown, so the agent cannot fake bubble's
  status lines.
- Making a writable repo read-only copies it in again from the host, so files the agent
  hid from git do not stay in a repo meant as a reference. `--no-sync` refuses the switch.

## [0.2.0] - 2026-12-16

First public release.

### Added

- `skills/claude/bubble-handoff`: a Claude Code skill that hands a task to a sandboxed
  `claude -p` agent and brings it back as a reviewed patch, with an installer
  (`skills/claude/install.sh`), permission rules for its helper, repo and sandbox
  toolchain checks, preset discovery in the project and `.bubble/` folders, and
  version-pinned, checksum-verified toolchain preset templates. Low-risk reviewed
  patches are applied without a prompt; for all others the skill explains its concerns and
  asks for approval.
- `SECURITY.md`: how to report a vulnerability, and what counts as one.

### Changed

- **License.** bubble is source-available under the Bubble Small Business License 1.0.0
  (see `LICENSE`). Personal and other noncommercial use is free, and so is use by schools,
  universities, public research organizations, charities and government institutions that
  are not run for profit. Commercial use is free for companies with fewer than 250 people
  and less than 10,000,000 USD revenue in the prior tax year, counted across the whole
  corporate group; larger companies can evaluate bubble for 30 days and then need a paid
  commercial license. Investment raised does not count toward the limits, and a company
  that passes them while using bubble has 90 days to get a commercial license. Work done
  for a specific client is free only if both sides qualify.

### Fixed

- `bubble export -o` pointed at the default patch path deleted the patch it had just written
  and still reported success. The patch now stays, however the path is spelled, and a symlink
  planted at that path is replaced instead of written through.
- Preset `path:` entries other than `.local/bin` never reached `PATH` in `bubble shell` or
  `bubble run`: both start a login shell, and Debian's `/etc/profile` replaces `PATH` for
  non-root users. Images now restore the entries from `/etc/profile.d`. Existing sandboxes
  with preset path entries rebuild their image once on the next launch.

## 0.1.0 - 2026-12-15

Internal version, never published.

### Added

- `bubble shell`: create or resume a per-project sandbox (Lima VM + gVisor `runsc`
  container, `no-new-privileges`, non-root run user) and drop into a shell. The project is
  rsync-copied in, never bind-mounted, filtered by `.bubbleignore`.
- `bubble run -- <cmd>`: run one command non-interactively in the same container
  `bubble shell` uses, with stdin/stdout/stderr passed through, the exit code propagated,
  and arguments passed as an exact argv. `--no-sync` runs against the workspace as the
  last session left it. Interrupting a run removes its container.
- `bubble export`: bring the agent's changes back as a reviewed patch, including
  untracked files, with `--apply` (atomic, index left clean, never commits), `--merge`
  (three-way), `--dry-run`, `-o <path>`, `--stdout` and `--no-untracked`. Refuses when the
  host `HEAD` is not an ancestor of the sandbox `HEAD`.
- Tool presets (`--preset`): declarative, repeatable bundles of an install script and
  VM-native credential paths. Built-ins: `claude-code`, `cursor-agent`; user presets are
  YAML files. A bare `bubble shell` installs no agent tooling.
- VM-native credentials: agent logins live only inside the VM, persist across sessions,
  and are never synced or mounted from the host.
- Custom images: `bubble shell -f <Dockerfile>`, composable with presets.
- Shared VM mode (`--shared`): many projects in one `bubble-shared` VM with
  per-project workspaces and credentials, and a binding that later commands follow.
- Networking and compose: per-project CNI networks (`--network`), and
  `bubble compose up|down|logs|ps|restart` driving `nerdctl compose` inside the sandbox.
- `bubble status` (read-only state readout, `--log` for host and VM logs), `bubble ls`
  (fleet listing), `bubble destroy` (with `--shared`), and `--version`.
- Setup, build and session logs under `~/.config/bubble/sandboxes/<name>/`.

### Security

- The export path shares no writable directory with the sandbox: the export container
  mounts only the workspace, streams the patch over stdout, and host-side bubble writes
  the patch file itself (temp file and rename, `0600`, output directory `0700`), refuses a
  symlinked output directory, and `--apply` applies the exported bytes from stdin.
- Export runs git with `core.fsmonitor` and `core.hooksPath` overridden and with
  `--no-ext-diff --no-textconv`.
- New VMs mount no writable host directory; `bubble shell` warns when a VM created by an
  older build still mounts the export output directory.
- One session or run per project directory at a time.

[Unreleased]: https://github.com/rawmind/bubble/compare/v0.7.1...HEAD
[0.7.1]: https://github.com/rawmind/bubble/compare/v0.7.0...v0.7.1
[0.7.0]: https://github.com/rawmind/bubble/compare/v0.6.1...v0.7.0
[0.6.1]: https://github.com/rawmind/bubble/compare/v0.6.0...v0.6.1
[0.6.0]: https://github.com/rawmind/bubble/compare/v0.5.5...v0.6.0
[0.5.5]: https://github.com/rawmind/bubble/compare/v0.5.4...v0.5.5
[0.5.4]: https://github.com/rawmind/bubble/compare/v0.5.3...v0.5.4
[0.5.3]: https://github.com/rawmind/bubble/compare/v0.5.2...v0.5.3
[0.5.2]: https://github.com/rawmind/bubble/compare/v0.5.1...v0.5.2
[0.5.1]: https://github.com/rawmind/bubble/compare/v0.5.0...v0.5.1
[0.5.0]: https://github.com/rawmind/bubble/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/rawmind/bubble/compare/v0.3.1...v0.4.0
[0.3.1]: https://github.com/rawmind/bubble/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/rawmind/bubble/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/rawmind/bubble/releases/tag/v0.2.0
