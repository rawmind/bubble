# Workspaces

A workspace is the copy of your project inside the sandbox. It can hold several repos, and you can
save its setup under a name.

- [What is kept](#what-is-kept)
- [Get new changes from your Mac](#get-new-changes-from-your-mac)
- [Add other repos](#add-other-repos)
- [Save your setup](#save-your-setup)
- [Allowed sites](#allowed-sites)
- [One VM for several projects](#one-vm-for-several-projects)
- [Memory](#memory)

## What is kept

| | Closing the shell | `bubble reset` | `bubble destroy` |
|---|---|---|---|
| The agent's changes | Kept | **Deleted** | **Deleted** |
| Installed dependencies in the project | Kept | **Deleted** | **Deleted** |
| Logins of tools installed by a preset | Kept | Kept | **Deleted** |
| Anything else outside the project, such as `npm install -g` | **Deleted** | **Deleted** | **Deleted** |
| Your files on your Mac | Not touched | Not touched | Not touched |

Install tools you always need with a [preset](presets.md), so that they are there every time.

Export the work you want to keep before you reset or destroy. `bubble destroy` also deletes the
patches in bubble's own output folder. `bubble destroy --shared` keeps them.

You can open several shells in one workspace. They share the same files, and nothing stops two agents
from overwriting each other's changes.

## Get new changes from your Mac

bubble copies your project in once. After that, edits on your Mac do not reach the sandbox by
themselves. If you are on a different commit than at the last copy, bubble tells you at the next
start. It does not notice uncommitted edits.

```
bubble reset                  # copy everything in again
bubble run --sync -- make     # copy everything in again, then run a command
```

**Both delete changes in the sandbox that you have not exported.** `reset` asks first;
`run --sync` does not.

Close every shell of the project first. bubble refuses both while one is open.

To keep files out of the sandbox, see [Secrets in your project](security.md#secrets-in-your-project).

## Add other repos

An agent often needs a second repo, such as a library or the client of an API:

```
bubble shell --preset claude-code --with ~/work/lib --with ~/work/client:rw
```

| In the sandbox | The agent can |
|---|---|
| `~/bubble/app` | Read and change it |
| `~/bubble/lib` | Only read it |
| `~/bubble/client` | Read and change it, because of `:rw` |

bubble remembers added repos, so you need `--with` only once.

```
bubble repo ls                # list the repos
bubble repo rm lib            # remove one from the sandbox
bubble reset --repo lib       # copy one in again
```

**Good to know**

- If two folders have the same name, choose another one: `--with ~/other/lib=other-lib`.
- To change a repo later, add it again with `:rw` or `:ro`. Your work is kept.
- Builds and `npm install` need to write, so they fail in a read-only repo. Use `:rw`.
- You can add only the top folder of a git repo, not a worktree or a submodule.
- **Read-only does not mean private.** The agent can read the whole repo and its history, and could
  send it out.

[Export](export.md) brings back the changes of each writable repo.

## Save your setup

bubble calls a saved setup a *named workspace*, and `--ws` is short for it. In your project's folder, run:

```
bubble workspaces create acme
```

If the project already has a sandbox, this takes over its repos and the presets of its last image build. For a
new project, add the options you would give to `bubble shell`, such as `--preset claude-code --with ../lib`. See
[all options](commands.md#bubble-workspaces).

The command writes `~/.config/bubble/workspaces/acme.yaml` and prints it. Change it later with
`bubble workspaces edit acme`, which opens it in your editor and checks it afterwards. You can also write the
file yourself:

```yaml
main: ~/work/app
presets: [claude-code, zsh]
repos:
  - path: ~/work/lib
  - path: ~/work/client
    writable: true
```

Then start it from any folder:

```
bubble shell --ws acme
bubble export --ws acme --apply
```

| Setting | Meaning |
|---|---|
| `main` | The main project. The shell starts here |
| `presets` | Tools to install, in this order. See [Presets](presets.md) |
| `repos` | Other repos: `path`, and if needed `name` and `writable: true` |
| `dockerfile` | [Your own Dockerfile](presets.md#your-own-dockerfile), instead of bubble's image |
| `allow` | The only [sites the agent can reach](#allowed-sites) |
| `as` | Another folder name for the main project in the sandbox |
| `shared` | `true` puts it in [one VM with your other projects](#one-vm-for-several-projects) |

**Good to know**

- The file name must end in `.yaml`; bubble does not find `.yml`.
- Paths start with `/` or `~/`.
- It is the same sandbox that `bubble shell` uses in the `main` folder.
  Without `--ws`, bubble ignores the saved presets and Dockerfile, and rebuilds the image without them.
- Removing a repo from the file does not delete its copy. bubble prints the command that does.
- bubble reads these files only from your own settings folder, never from a project.

## Allowed sites

By default the agent can reach the whole internet. `allow` in a [saved setup](#save-your-setup) limits the
sandbox to the sites you list:

```yaml
main: ~/work/app
presets: [claude-code]
allow:
  - api.anthropic.com
  - github.com
  - "*.npmjs.org"
```

- `github.com` allows only that name. `"*.npmjs.org"` allows every name below `npmjs.org`, but not
  `npmjs.org` itself. `allow: []` blocks every site. The list can have up to 200 sites.
- Claude Code needs `api.anthropic.com`. To log in with a Claude account, also add `claude.ai` and
  `platform.claude.com`, and keep them: the login is renewed there. Updates come from `downloads.claude.ai`.
- Only HTTP on port 80 and HTTPS on port 443 get through, and only for programs that use the `HTTP_PROXY`
  and `HTTPS_PROXY` variables, as curl, git, npm, pip and Claude Code do. For git, use `https://` addresses
  instead of SSH.
- A blocked HTTPS site shows up as `Connection reset by peer`, a blocked HTTP site as error 403.
- Changes to the list apply from the next start with `--ws`, also to sessions that are already open.

To see what the sandbox asked for, and what to add to the list:

```
bubble network log --ws acme
bubble network log --ws acme --blocked
```

**What it does not do**

- **An allowed site can still receive your code.** An agent that may reach `github.com` can push to any
  repo there that it has access to. Keep the list short.
- **It checks names, not content.** Some networks that host many sites, such as CDNs, may pass a request
  inside an allowed connection on to another of their sites.
- It works only with `--ws`. `bubble shell` in the same folder without `--ws` is not limited.
- It does not limit the image build, so install steps of presets can reach every site.
- **It does not limit compose services.** Containers that `bubble compose up` starts can reach every site. The
  limited sandbox cannot talk to them: it does not start while the stack is up, and a stack started later is out
  of its reach.
- It cannot be used together with `--network`.

## One VM for several projects

By default, each project has its own VM. With `--shared`, projects use one VM together, which saves memory
and disk space:

```
bubble shell --shared --preset claude-code
```

- Use `--shared` at every start, or `shared: true` in a saved setup.
- Each project keeps its own files and logins, so you log in once per project.
- Services of different projects cannot use the same port. See
  [Compose](compose-networking.md#several-projects-in-one-vm).
- You cannot delete only one project. `bubble destroy --shared` deletes the VM with all of them.

## Memory

All sessions in a VM share its memory. bubble keeps a tenth of it, at least 1 GiB, for the VM itself.
When the sandbox uses up the rest, Linux stops programs in it. You see `Killed` or exit code 137.
Sometimes the whole session ends. Your files are kept.

The usual cause is tests that start one worker per CPU. Try fewer, for example with Jest:

```
npx jest --maxWorkers=2 --workerIdleMemoryLimit=1GB
```
