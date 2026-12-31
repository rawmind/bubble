# Commands

Run these commands on your Mac, in your project's folder. Most of them take `--ws <name>`, which uses a
[saved setup](workspaces.md#save-your-setup) from any folder.

| Command | What it does |
|---|---|
| [`bubble shell`](#bubble-shell) | Opens a shell in the sandbox |
| [`bubble run`](#bubble-run) | Runs one command in the sandbox |
| [`bubble export`](#bubble-export) | Brings the agent's changes back |
| [`bubble reset`](#bubble-reset) | Copies your project in again |
| [`bubble status`](#bubble-status) | Shows this project's sandbox |
| [`bubble ls`](#bubble-ls) | Lists all sandboxes |
| [`bubble network log`](#bubble-network-log) | Lists the sites the sandbox connected to |
| [`bubble repo`](#bubble-repo) | Lists or removes added repos |
| [`bubble workspaces`](#bubble-workspaces) | Saves a setup under a name, and edits or lists the saved ones |
| [`bubble presets ls`](#bubble-presets-ls) | Lists presets |
| [`bubble compose`](#bubble-compose) | Runs databases and other services safely in the sandbox |
| [`bubble destroy`](#bubble-destroy) | Deletes the sandbox |

## `bubble shell`

Opens a shell in the sandbox. The first start creates the sandbox; later starts continue where you left
off.

```
bubble shell --preset claude-code
bubble shell --ws acme
```

| Option | Meaning |
|---|---|
| `--preset <name or path>` | Install a [preset](presets.md). Repeat it for more |
| `--ws <name>` | Use a saved setup |
| `--with <path>[=<name>][:rw]` | [Add another repo](workspaces.md#add-other-repos) |
| `--as <name>` | Name of the project's folder in the sandbox |
| `-f`, `--file <Dockerfile>` | Build the sandbox from [your own Dockerfile](presets.md#your-own-dockerfile). Replaces the one from a saved setup |
| `--shared` | Use [one VM with your other projects](workspaces.md#one-vm-for-several-projects) |
| `--network <name>` | Join another container network |

A project that uses the shared VM needs `--shared` every time, or `shared: true` in its saved setup.

## `bubble run`

Runs one command without a terminal, for scripts. It takes the same options as `bubble shell`.

```
bubble run -- npm test
bubble run --preset claude-code -- claude -p --dangerously-skip-permissions "Fix the failing test"
bubble run --sync -- make test
```

| Option | Meaning |
|---|---|
| `--sync` | Copy the project in first. **Deletes changes you have not exported**, without asking |
| `--no-sync` | Never copy the project in, even the first time |

- Everything after `--` goes to the command exactly as you typed it.
- The exit code is the command's own. It is 125 if bubble itself fails, and 128 plus the signal number if
  bubble is interrupted, such as 130 after Ctrl-C.
- It does not start while another session of the same project is open.
- **Treat its output as untrusted,** especially if another AI agent reads it.

## `bubble export`

Brings the agent's changes back. See [Export](export.md).

| Option | Meaning |
|---|---|
| `--dry-run` | List the changes, write nothing |
| `--apply` | Change your files, without committing |
| `--allow-delete` | With `--apply`: also delete files that git cannot restore |
| `-o`, `--output <file>` | Write the patch to this file |
| `--stdout` | Print the patch |
| `--repo <name>` | Export only this repo |
| `--no-untracked` | Leave out new files |
| `--pending applied` or `dropped` | Tell bubble that you applied the last patch yourself, or dropped it |

`--apply` cannot be combined with `--dry-run`, `-o` or `--stdout`.

## `bubble reset`

Deletes the sandbox's copy of your project and copies it in again. **Changes you have not exported are
lost.** Logins are kept.

| Option | Meaning |
|---|---|
| `-y`, `--force` | Do not ask first |
| `--repo <name>` | Copy only this added repo again |

It does not run while a session, a compose stack or an export of this project is active.

## `bubble status`

Shows the VM, the image and its presets, open sessions, repos and the paths bubble uses. It never changes
anything.

| Option | Meaning |
|---|---|
| `--log` | Also show the logs |

To get more detail in bubble's own log, set `BUBBLE_LOG_LEVEL=debug` on your Mac. The levels are `debug`, `info`,
`warn` (the default) and `error`.

## `bubble ls`

Lists all sandbox VMs and what runs in them. `*` marks the one of the current project. It never changes
anything.

## `bubble network log`

Lists the sites the sandbox connected to. Each row has the time, the result, how much was sent and received,
and the site. The VM must be running. It never changes anything.

| Result | Meaning |
|---|---|
| `open` | The saved setup has no [`allow`](workspaces.md#allowed-sites), so nothing is blocked |
| `allowed`, `blocked` | The site is on the list, or not |
| `failed` | The site did not answer, or the request was broken |

| Option | Meaning |
|---|---|
| `--blocked` | Show only what was blocked |
| `--tail <n>` | Show the latest `n` requests instead of 100. `0` shows all |

- The log is written outside the sandbox, so the agent cannot edit it. It holds site names, not paths.
- Without `allow`, the address in brackets is where the connection went. The name in front of it is what the
  program in the sandbox called the site, **and it can lie**. SSH and some others give no name.
- Lookups at the DNS server of the VM are not in the log, and neither is ping. **Without `allow`, an agent can
  hide data in the names it looks up.** With `allow`, there is no DNS, but programs that ignore the proxy are
  blocked without a trace.
- Only this project's own sandboxes are in the log. What the services of `bubble compose` connect to is not, and
  neither are connections from the sandbox to those services. **A service can pass data on without a trace.**
- Without `allow`, only IPv4 is logged. If you give the sandbox a network with IPv6, its IPv6 connections are
  missing.
- A site that takes more than 20 seconds to answer is `failed` until it does.
- Sizes without `allow` include packet headers, and appear a second or more after a connection ends.
- If the log cannot be started, the session starts anyway and prints a warning. That is also so when `--network`
  names a network that is not a bridge.
- To turn the log off, set `BUBBLE_NETWORK_LOG=off` on your Mac before you start the sandbox. With `allow`, the
  log is part of the limit and stays on.
- `bubble reset` keeps the log, `bubble destroy` deletes it. The VM drops the oldest entries when its logs get
  too big. With `allow`, the sandbox can open only about 50 connections a second after the first 1000. Without
  it, about 200 a second are logged after the first 10,000. bubble warns when connections were not
  logged, or when the log is too long to read. It cannot tell when the VM dropped old entries, which in a shared
  VM can also be due to another project.

## `bubble repo`

```
bubble repo ls             # list the repos in the sandbox
bubble repo rm lib         # remove one; the folder on your Mac stays
```

`rm` refuses if a writable repo has changes that are not on your Mac. `--force` drops them.

## `bubble workspaces`

```
bubble workspaces create acme     # save the setup of this project as acme
bubble workspaces edit acme       # open it in your editor
bubble workspaces ls              # list your saved setups
```

`create` writes one file, `~/.config/bubble/workspaces/acme.yaml`, and prints it. It starts nothing and never
replaces a file. See [Save your setup](workspaces.md#save-your-setup).

`ls` shows `needs --shared` for a project that uses the shared VM when its file lacks `shared: true`.

| Option of `create` | Meaning |
|---|---|
| `--main <folder>` | The main project. Default: the current folder |
| `--preset <name or path>` | A [preset](presets.md). Names come from your presets folder and the built-ins, never from the current folder |
| `--with`, `--as`, `-f`, `--shared` | As in [`bubble shell`](#bubble-shell) |
| `--allow <site>` | Limit the sandbox to [the sites you list](workspaces.md#allowed-sites). Repeat it for more |

If the project already has a sandbox, `create` also takes:

- its added repos, folder name and shared VM, always. `--with` adds to them.
- the presets of its last finished image build, unless you give `--preset`. Use `--preset ""` for none.
- the Dockerfile of its last finished image build, unless you give `-f`. Use `-f ""` for none.

`edit` uses `$EDITOR`, or else `$VISUAL` or `vi`, and checks the file when you close the editor. For VS Code, set
`EDITOR="code --wait"`, so that bubble waits for you. Changes apply at the next start with `--ws`. A new `main:` applies to every
command with `--ws` right away.

`ls` shows `invalid` for a workspace that cannot start, such as one with a missing preset or repo, with the reason below the table. `workspace` and `ws`
are short for `workspaces`.

## `bubble presets ls`

Lists the presets you can use, and which file each one comes from. See
[Where bubble looks](writing-presets.md#where-bubble-looks).

## `bubble compose`

Runs the services of your compose file in the sandbox. See [Compose](compose-networking.md).

| Command | Options |
|---|---|
| `up [service…]` | `-f <file>` |
| `down` | `-f <file>`, `-v` to delete the volumes too |
| `logs [service]` | `-f` to follow, `--tail <n>`, `--file <file>` |
| `ps` | `--file <file>` |
| `restart [service]` | `--file <file>` |

**`-f` means two things:** the compose file for `up` and `down`, but "follow" for `logs`.

## `bubble destroy`

Deletes the sandbox's VM with everything in it: changes, logins and volumes. It also deletes bubble's
files for that sandbox on your Mac, including exported patches in its output folder. Your project is not
touched.

| Option | Meaning |
|---|---|
| `--shared` | Delete the shared VM, with the sandboxes of all projects in it |

**It does not ask first, even when a shell is open.** Only `--shared` asks, if projects still use the shared
VM, and it refuses while a session is open. Export what you want to keep.

For a project in the shared VM, `bubble destroy` without `--shared` does not delete its sandbox.

`--shared` keeps the patches you already exported from those projects. The projects also stay set to the
shared VM, so the next `bubble shell --shared` creates it again.

## Tab completion

Add this to `~/.zshrc`:

```
autoload -Uz compinit && compinit
source <(bubble completion zsh)
```

For other shells, use `bubble completion bash`, `fish` or `powershell`.
