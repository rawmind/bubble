# Writing presets

A preset is a small YAML file that installs a tool. This page shows how to make one.

- [A first preset](#a-first-preset)
- [Keep logins and settings](#keep-logins-and-settings)
- [Copy a key from your Mac](#copy-a-key-from-your-mac)
- [Where bubble looks](#where-bubble-looks)
- [All fields](#all-fields)
- [When it fails](#when-it-fails)

> **A preset runs code.** Its commands run in the VM when the image is built, and bubble does not check
> them. Use only presets you trust.

## A first preset

Save this as `~/.config/bubble/presets/jq.yaml`:

```yaml
name: jq

install: |
  sudo apt-get update
  sudo apt-get install -y --no-install-recommends jq

verify: jq --version
```

Use it by its name:

```
bubble shell --preset claude-code --preset jq
```

`install` runs once, when the image is built. If `verify` fails, the build stops, so you never get a
sandbox with a tool that does not work. When you change the file, bubble rebuilds the image at the next
start.

`sudo` works while the image is built, but not in the running sandbox. Install what you need here.

## Keep logins and settings

Everything outside your project is reset when a session ends, except the paths under `mounts`:

```yaml
name: my-tool

mounts:
  - path: .my-tool
    kind: dir
    mode: "0700"

install: |
  npm install -g my-tool
```

`~/.my-tool` is now kept between sessions, including any login the tool saves there.

## Copy a key from your Mac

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

- The file is copied at every start, so a new key arrives with the next session.
- If it is missing, the sandbox does not start.
- This works only for presets in `~/.config/bubble/presets/`. A project you clone could otherwise ship a
  preset that takes your keys.

> **Anything in the sandbox can read the copied file and send it out.** Use a key made only for the
> sandbox, with no more access than it needs.

## Where bubble looks

For `--preset jq`, bubble looks for `jq.yaml` or `jq.yml` in this order:

1. The current folder
2. `~/.config/bubble/presets/`
3. The built-in presets

A path such as `--preset ./tools/jq.yaml` uses exactly that file.

A file in the current folder cannot replace a built-in preset or one of yours. bubble refuses it, because
a project you clone could contain one. A file in `~/.config/bubble/presets/` can replace a built-in; bubble
warns you then. In a [saved setup](workspaces.md#save-your-setup), the current
folder is not searched at all.

`bubble presets ls` shows what it finds:

| Status | Meaning |
|---|---|
| `used` | `--preset <name>` selects this one |
| `hidden` | Another place with the same name comes first |
| `refused` | It would replace a built-in or one of yours. Select it by path |
| `blocked` | A refused or invalid file with the same name is in the way |
| `invalid` | The file has a mistake, shown below the table |

## All fields

| Field | Needed | Meaning |
|---|---|---|
| `name` | Yes | Lowercase letters, digits and `-`, up to 32 characters |
| `install` | This or `mounts` | Commands that install the tool |
| `mounts` | This or `install` | Paths to keep between sessions |
| `mounts[].path` | Yes | A path in the home folder, such as `.config/tool` |
| `mounts[].kind` | Yes | `dir` or `file` |
| `mounts[].mode` | Yes | Permissions in quotes, such as `"0700"` |
| `mounts[].init` | No | First contents of a `file`, if it does not exist yet |
| `path` | No | Folders in the home folder to add to `PATH` |
| `verify` | No | Commands that prove the tool works |
| `copy` | No | Files to copy from your Mac |
| `copy[].from` | Yes | The file on your Mac, starting with `~/` or `/`, up to 1 MiB |
| `copy[].to` | Yes | Its place in the sandbox, directly inside one of the `dir` mounts |

The built-in presets use the same format, so they are good examples:
[all built-in presets](https://github.com/rawmind/bubble/tree/master/internal/preset/builtin).

## When it fails

- **A mistake in the file** is reported before anything is built, with all mistakes at once.
- **A failed `install` or `verify`** stops the start. The output is in
  `~/.config/bubble/sandboxes/<sandbox>/build.log`. `bubble status` shows that folder as `Sandbox dir`, and
  `bubble status --log` prints the file.
- **Two presets that keep the same path** cannot be used together.

> Do not print keys or tokens in `install`. The build log is a plain file on your Mac.
