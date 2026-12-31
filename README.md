# bubble

**Run coding agents on your Mac without giving them your Mac.**

<img width="70%" alt="Claude Code runs the tests and fixes a bug inside a bubble sandbox" src="https://github.com/rawmind/bubble/releases/download/v0.5.2/bubble-demo.gif">

bubble copies your project into a sandbox: a virtual machine with a locked-down container inside.
The agent works there on the copy. Your files change only when you bring the work back.

## Try it

You need a Mac and [Homebrew](https://brew.sh).

```
brew install rawmind/tap/bubble
```

**1. Start a sandbox** in your project's folder. bubble copies the whole folder, also files that git
ignores, such as `.env`. First list what the agent should not get in a file named `.bubbleignore`.
The first start takes several minutes.

```
bubble shell --preset claude-code
```

`--preset claude-code` installs Claude Code in the sandbox.

**2. Run Claude Code** inside it and log in. The login is kept for next time.

```
claude
```

In the sandbox, Claude works without asking for permission at every step.

**3. Bring the work back.** In another terminal, in the same folder on your Mac:

```
bubble export --dry-run    # see what changed
bubble export --apply      # change your files, without committing
```

More detail: [Getting started](docs/getting-started.md).

## What it protects

| The agent can | The agent cannot |
|---|---|
| Change the copy of your project | Change your real files |
| Install tools and run any command in the sandbox | See the rest of your Mac |
| Use the logins you make inside the sandbox | Use your Mac's logins. It gets only the keys you make for it |
| Reach the internet | Commit or push from your Mac |

**The agent can still send out whatever it can read**, including secrets in your project's files.
Always review the changes before you run them.

## Documentation

| I want to… | Read |
|---|---|
| Set up my first sandbox | [Getting started](docs/getting-started.md) |
| Work with several repos, or save my setup | [Workspaces](docs/workspaces.md) |
| Bring changes back to my Mac | [Export](docs/export.md) |
| Add tools, GitHub access or zsh | [Presets](docs/presets.md) |
| Run my databases and other services safely in the sandbox | [Compose](docs/compose-networking.md) |
| Look up a command | [Commands](docs/commands.md) |
| Know what is protected and what is not | [Security](docs/security.md) |
| Fix a problem | [Troubleshooting](docs/troubleshooting.md) |

[All pages](docs/README.md)

## Contributing

Bug reports and ideas are welcome as [issues](https://github.com/rawmind/bubble/issues). For a larger
change, please open an issue before you write the code. [Testing](docs/testing.md) explains how to
run and write the tests. Report security problems [privately](SECURITY.md).

## License

[Apache License 2.0](LICENSE). Copyright 2026 Andrei Kovrov.
