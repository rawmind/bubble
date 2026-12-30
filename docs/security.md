# Security

bubble assumes that the agent, and all code it runs, may do harm. This page says what that code can and
cannot do.

- [In short](#in-short)
- [How it is isolated](#how-it-is-isolated)
- [Logins](#logins)
- [Secrets in your project](#secrets-in-your-project)
- [What you still have to watch](#what-you-still-have-to-watch)

## In short

| | |
|---|---|
| Your files | Safe until you run `bubble export --apply` |
| The rest of your Mac | Not visible in the sandbox |
| Your Mac's logins and keys | Not in the sandbox, unless you use a preset that copies one |
| Your project's code | The agent can read it and send it out |
| The internet | Open. The agent can reach every site, unless you [list the allowed ones](workspaces.md#allowed-sites). [See where it went](commands.md#bubble-network-log) |
| Other projects | Not visible, unless you add them |

## How it is isolated

```
Your Mac  >  virtual machine  >  gVisor container  >  copy of your project
```

- **A virtual machine** has its own Linux and does not mount your folders.
- **[gVisor](https://gvisor.dev)** stands between the programs in the container and the VM's Linux kernel.
- **A copy** of your project is all the agent gets. Changes come back only as a patch, which bubble builds
  on your Mac without running anything from the sandbox.

`sudo` does not work in the running sandbox, on purpose. [Architecture](architecture.md) has the details.

## Logins

You log in to the agent once, inside the sandbox. That login stays in the VM until you run
`bubble destroy`. bubble does not read or copy your Mac's own login.

Two built-in presets, `git-ssh` and `github-cli`, copy a key or token that you made for the sandbox. Your
own presets can do the same. bubble names each file it copies.

In the shared VM, each project has its own logins and cannot read those of others.

## Secrets in your project

Your project is copied with everything in it, including files that git ignores, such as `.env`. List what
the agent should not get in `.bubbleignore`:

```
.env
secrets/
```

**Do this before the first start.** bubble reads the list when it copies the project in. If you add
something later, run `bubble reset`; until then the file is still in the sandbox. The patterns are those of
`rsync`, which are close to `.gitignore` but not the same.

**This does not hide the git history.** If a secret was ever committed, the agent can still find it there.
Replace such a secret with a new one.

## What you still have to watch

- **Review each patch** before you apply it, and again before you run the result. Look closely at scripts,
  build files, CI workflows and files that instruct AI agents, such as `CLAUDE.md`.
- **Do not trust output from the sandbox.** It may try to mislead you, or another agent that reads it.
- **Do not rely on the network log as proof that nothing left the sandbox.** It does not show everything, such as
  data hidden in DNS lookups. See [what is missing](commands.md#bubble-network-log). To limit where data can go,
  use [`allow`](workspaces.md#allowed-sites).
- **Give it few keys,** each with as little access as possible.
- **Use only presets and Dockerfiles you trust.** They run code.

Found a security problem? Please [report it privately](../SECURITY.md).
