# Getting started

This page takes you from nothing to an agent's change in your own files.

## 1. Install

```
brew install rawmind/tap/bubble
```

This also installs [Lima](https://lima-vm.io), which runs the virtual machine. bubble works only on
macOS, and your Mac needs `git`.

<details>
<summary>Build from source instead</summary>

You need Go 1.26.4 and Lima 0.21.0 or newer (`brew install lima`).

```
git clone https://github.com/rawmind/bubble.git
cd bubble
make build
```

The program is then at `./bin/bubble`. Copy it to a folder on your `PATH`.

If macOS refuses to open the program you built, run `xattr -d com.apple.quarantine ./bin/bubble`.
Do this only for a program that you built yourself.

</details>

## 2. Start a sandbox

Go to your project:

```
cd ~/work/app
```

**First, keep secrets out.** bubble copies the whole folder, also files that git ignores, such as `.env`.
List what the agent should not get in a file named `.bubbleignore` there:

```
.env
secrets/
node_modules/
```

`node_modules/` is there because packages installed on a Mac may not work in the sandbox, which runs Linux.
Install them again inside. More in [Secrets in your project](security.md#secrets-in-your-project).

Then start the sandbox:

```
bubble shell --preset claude-code
```

`--preset claude-code` tells bubble to install Claude Code. A [preset](presets.md) is a tool that bubble
installs in the sandbox.

The first start takes several minutes: bubble creates the virtual machine, installs the tools and
copies your project in. Later starts are much faster.

You are now in a shell inside the sandbox. Your project is in `~/bubble/app`.

> **Use `--preset` every time.** bubble does not remember it. Without it you get a sandbox with no
> agent. To avoid typing it, [save your setup](workspaces.md#save-your-setup).

## 3. Run the agent

```
claude
```

Log in when it asks. You do this once: the login stays in the sandbox, and your Mac's own login is
never used.

The agent can now read, change and run your project. It works on a copy, so nothing on your Mac
changes.

> **Claude does not ask for permission here.** In the sandbox, bubble starts it so that it runs commands
> and edits files without asking. Your Mac is safe from this. But if you give the agent a key, for
> example for GitHub, it can use that key without asking you.

Type `exit` to leave the sandbox. Your work is kept.

## 4. Look at the changes

Wait until the agent has stopped working. Then open another terminal on your Mac, in the same project
folder:

```
bubble export --dry-run
```

This lists what the agent changed. To read the whole change, write it to a file:

```
bubble export -o ~/agent.patch
```

## 5. Bring them back

```
bubble export --apply
```

Your files now have the agent's changes. Nothing is committed: review them with `git diff`, then
commit them yourself.

## Next time

Run the same `bubble shell --preset claude-code` in the same folder. The sandbox is as you left it.

**bubble does not copy new changes from your Mac by itself.** If you edited files or switched
branches on your Mac:

1. Bring the agent's work back with `bubble export --apply`.
2. Close every shell of this sandbox with `exit`.
3. Run `bubble reset`. It asks first, then **deletes everything in the sandbox's copy** and copies your
   current files in.
4. Start the shell again.

## Where to go next

- [Work with several repos](workspaces.md#add-other-repos)
- [Let the agent push to GitHub](presets.md#push-to-github)
- [What is protected, and what is not](security.md)
