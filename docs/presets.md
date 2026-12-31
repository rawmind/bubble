# Presets

A preset installs a tool in the sandbox and keeps its login and settings between sessions. Without a
preset you get only git, curl, ripgrep, Node.js, a shell and a few basic tools.

```
bubble shell --preset claude-code --preset zsh
```

Give the presets **every time**, because bubble does not remember them. If you leave one out, bubble
rebuilds the sandbox without that tool. To avoid typing them,
[save your setup](workspaces.md#save-your-setup) with `bubble workspaces create <name>`.

## Built-in presets

| Preset | What you get |
|---|---|
| `claude-code` | Claude Code |
| `cursor-agent` | Cursor's agent |
| `git-ssh` | [Push to GitHub and sign commits](#push-to-github) |
| `github-cli` | [Issues and pull requests with `gh`](#issues-and-pull-requests) |
| `python-310` | Python 3.10 and uv |
| `zsh` | [zsh instead of bash](#zsh) |

`bubble presets ls` lists them together with your own. To add another tool, see
[Writing presets](writing-presets.md).

> **`claude` does not ask before it acts.** With this preset, Claude Code runs commands and changes files
> without asking for permission. That is what the sandbox is for. But if you give it a key, for example for
> GitHub, it can use that key without asking too.
>
> This applies to `claude` typed in `bubble shell`. In `bubble run`, add `--dangerously-skip-permissions`
> yourself.

## Push to GitHub

`git-ssh` gives the agent keys made only for the sandbox. It works with GitHub only.

**1. Create the keys** on your Mac:

```
ssh-keygen -t ed25519 -N '' -f ~/.ssh/bubble-sandbox_auth
ssh-keygen -t ed25519 -N '' -f ~/.ssh/bubble-sandbox_signing
git config -f ~/.ssh/bubble-sandbox_identity user.name "Your Name"
git config -f ~/.ssh/bubble-sandbox_identity user.email "you@example.com"
```

Use an email address that is verified on your GitHub account.

**2. Add them on GitHub:** `bubble-sandbox_auth.pub` as an **Authentication Key** and
`bubble-sandbox_signing.pub` as a **Signing Key**.

**3. Start the sandbox:**

```
bubble shell --preset claude-code --preset git-ssh
```

> **The agent can now push without your review,** to every repo that your account can write to. Anything
> running in the sandbox can also read the keys.

To limit that:

- **One repo only:** add `bubble-sandbox_auth.pub` as a deploy key with write access to that repo,
  instead of as an Authentication Key.
- **Protect your main branch,** also for administrators, so that changes need a reviewed pull request.
- **Remember GitHub Actions:** a push to any branch can change a workflow, which may use the repo's secrets.

"Verified" on these commits means that the sandbox signed them, not that you reviewed them. To take the
keys back, delete them on GitHub. Leaving out the preset does not remove them from the sandbox.

## Issues and pull requests

`github-cli` adds GitHub's `gh` command. It needs a token:

1. [Create a fine-grained token](https://github.com/settings/personal-access-tokens/new) with an expiry
   date, only for the repos the agent works on. Give it *Pull requests: Read and write*,
   *Issues: Read and write* and *Contents: Read-only*.
2. Copy the token, then save it on your Mac:

   ```
   (umask 077; pbpaste > ~/.config/bubble/sandbox-github-token)
   ```

3. Add it to the presets you already use:

   ```
   bubble shell --preset claude-code --preset git-ssh --preset github-cli
   ```

The agent can now open issues and pull requests in your name. With these permissions the token cannot
push; pushing needs `git-ssh`. When the token expires, save a new one the same way.

## zsh

`zsh` opens zsh with completion, history search on the arrow keys, and a prompt with the folder and git
branch. The history is kept. Your Mac's own `.zshrc` is not used.
`bubble run` still uses bash.

## Your own Dockerfile

```
bubble shell -f ./Dockerfile.dev --preset claude-code
```

bubble builds your Dockerfile first and adds the presets on top. Without `-f` it uses its own image.
Use `-f` every time, like `--preset`, or put `dockerfile: ~/work/app/Dockerfile.dev` in your
[saved setup](workspaces.md#save-your-setup). `-f` replaces the one from the saved setup.

Your Dockerfile must create a user named `wanderer` with a home folder, for example with
`RUN useradd -m -s /bin/bash wanderer`. Some presets, such as `git-ssh`, also need `sudo` without a
password while the image is built, if a tool they use is missing.
[Dockerfile.bubble](https://github.com/rawmind/bubble/blob/master/Dockerfile.bubble) is an example.
