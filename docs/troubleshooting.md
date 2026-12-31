# Troubleshooting

Find the message you see, or the closest description. Every error from bubble starts with `bubble: error:`.

- [Starting](#starting)
- [Running](#running)
- [Copying your project in](#copying-your-project-in)
- [Export](#export)
- [Compose](#compose)
- [Known limits](#known-limits)

## Starting

### `limactl not found`

bubble needs Lima. Install it with `brew install lima`.

### `limactl … found, but bubble requires >= 0.21.0`

Lima is too old. Run `brew upgrade lima`.

### macOS says bubble "cannot be opened"

This happens only with a program you built from source. Run `xattr -d com.apple.quarantine ./bin/bubble`.
It tells macOS to trust the file, so do this only for one you built yourself.

### The agent's command is not found

You started the sandbox without its preset. Leave it and start again with, for example,
`bubble shell --preset claude-code`. Your work and login are kept.

### The preset's build failed

The output is in `build.log`, in the folder that `bubble status` shows as `Sandbox dir`.
`bubble status --log` prints it. See
[When it fails](writing-presets.md#when-it-fails).

### The sandbox does not have my latest changes

bubble copies your project in only once. See
[Get new changes from your Mac](workspaces.md#get-new-changes-from-your-mac).

## Running

### `Killed`, or exit code 137

The sandbox ran out of memory, usually because tests start one worker per CPU. Try fewer, for example
`npx jest --maxWorkers=2`. See [Memory](workspaces.md#memory).

### The VM does not answer

bubble gives up after about a minute and prints what to do. If trying again does not help:

```
limactl stop --force <vm>
```

`bubble ls` shows the VM's name. This ends everything that runs in the VM, for the shared VM in every
project. Saved files stay, but files written in the last seconds may be lost. If an open session hangs,
close its terminal first. Do not use `bubble destroy` for this, because it deletes your work.

### A session is reported as open, but it is not

bubble was stopped with `kill -9`, or your Mac crashed, and the session's container is still there. The
error message, or `bubble status`, helps you find it. Remove it with the command in the message.

### `sudo` does not work

That is on purpose. Install tools with a [preset](writing-presets.md) instead.

## Copying your project in

### `refusing to reset the sandbox workspace`

```
bubble: error: refusing to reset the sandbox workspace while ...
```

**Fix:** the message names what is still using the workspace. Exit the live session, run
`bubble compose down`, or let the export finish, then run `bubble reset` again.

If it names a session container but no `bubble shell` or `bubble run` for this directory is
open, the container was left by one that did not end cleanly, for example after bubble was
killed with `kill -9`. The message gives the command that removes it.

### `no completed copy is recorded`

```
bubble: error: no completed copy is recorded for this sandbox's workspace (it was created by
an older bubble, or the last copy was interrupted), and copying the host project in again
would overwrite ...
```

**What it means:** the next entry has to copy your project in once more, but a session,
compose stack or export for this project is still using the workspace.

**Fix:** follow the end of the message: exit the session, run `bubble compose down`, or let
the export finish. Then run the command again.

### `files on the host changed while bubble copied them`

```
bubble: error: files on the host changed while bubble copied them, twice in a row: "dist/app.js".
Stop whatever is writing them and run the command again
```

**What it means:** something on your Mac, such as a build, a watcher or an editor, kept writing
files in the project while bubble copied it in. bubble copies once more when that happens, and
stops after the second time so that the sandbox does not start from a half-written project.

**Fix:** stop the program that writes the named files, or add them to `.bubbleignore` if the
sandbox does not need them. Then run the command again.

## Export

### `bubble has no record of what was copied`

```
bubble: error: bubble has no record of what was copied into this sandbox, so it cannot tell
the agent's changes from yours ...
```

**What it means:** the sandbox was set up by bubble 0.3.x or older, which kept no copy
record, or the record was removed. bubble never makes a new record from
your files as they are now, because that would mix your own changes into the agent's.

**Fix:** if the sandbox holds work you want, export it with the bubble version you used
before and apply or keep the patch. Then run `bubble reset`, which copies the project in
again with a record (`bubble reset --repo <name>` for a writable added repo). **Reset
discards every sandbox change you have not exported.**

Related guard: `export` also needs an existing sandbox. If none exists yet, it tells you to
run `bubble shell` first.

### The copy record could not be checked

bubble uses the git on your Mac to read its copy record. If that git stops working, for
example because a macOS update removed the Command Line Tools, every export stops. The
record and the work in the sandbox are untouched.

**Fix:** run `git --version` on the Mac. If it fails, repair git (`xcode-select --install`
for Apple's git), then export again. **Do not run `bubble reset`**: it discards the work in
the sandbox and does not repair git.

### The copy record is damaged

The record is there, but its files on the Mac are damaged, missing or unreadable. The work in
the sandbox is untouched, but bubble can no longer tell it from what was copied in.

**Fix:** if you have a backup of `~/.config/bubble/sandboxes/<name>/base`, or its permissions
changed, restore it and export again. Otherwise copy the work you need out of the sandbox by
hand first. Only then run `bubble reset`, which copies the project in again with a new record.
**Reset discards everything in the sandbox.**

If the message says a newer bubble wrote the record, nothing is damaged: export with that
version of bubble.

### The last apply did not finish

An `--apply` that failed part way, or was cut short, leaves a marker. Every export refuses
until you settle it, because bubble cannot know which files on your Mac hold the new
version. The failure message lists, per file, whether your Mac holds the old or the new
version.

**Fix:** finish the apply by hand (the patch path is in the message) and run
`bubble export --pending=applied`, or undo what it changed (`git apply -R <patch>` where it
applies) and run `bubble export --pending=dropped`. `applied` is refused, with the names of
the files, while your Mac still lacks part of the patch. With several repos, add
`--repo <name>`. A `bubble reset` also clears the marker, and says where the patch was.

### The patch deletes files that git cannot bring back

```
bubble: error: nothing was applied, because the patch deletes files that git cannot bring
back on the host ...
```

The patch deletes files that are untracked on your Mac, or that have changes you have not
committed, so git could not restore them. Each one is named with its state.

**Fix:** write the patch with `bubble export -o <file>` and review it, commit or move the
files you want to keep, or run `bubble export --apply --allow-delete` to apply anyway.

### Files kept changing

bubble reads the sandbox while the agent may still be writing. If the files it lists change
before it has read them, it reads everything once more; if they change again, it stops
and writes nothing. Wait until the agent is idle, then export again. The message names the
last file that moved. If nothing is writing that file, check that the sandbox user can read
it.

### The sandbox user cannot read a file

A new or changed file has permissions that keep the sandbox user from reading it, or root
owns it. bubble names such files and writes nothing, so that the patch never silently
leaves out work.

**Fix:** in the sandbox, run `chmod u+r <file>`, then export again. A new file you do not need
can also be deleted or added to `.gitignore`. That does not work for a file that was copied
in: `.gitignore` has no effect on it, and deleting it puts the deletion in the patch. If root
owns a file of the project, starting `bubble shell` gives it back to the sandbox user. It
does not do that for repos added to the project.

### The patch cannot be applied safely

The patch would add a file where your Mac has a file or folder that was never copied in.
The message names the path. There are six causes, with different fixes:

- **You applied the last patch by hand.** Run `bubble export --pending=applied`, then export
  again. This also works if the agent has worked on since. `bubble export --apply` avoids
  the extra step.
- **You edited a file after applying the patch by hand, or applied an older patch.** bubble
  cannot tell your version from the agent's, so it names the file and does not record it.
  Move your version aside, put back the file as it was before the patch (for a new file,
  nothing), run `bubble export --apply`, then merge your version in.
- **You made a file of that name on your Mac yourself.** Move or rename one of the two, then
  export again. Or bring the two in line with `bubble run --sync` or `bubble reset`. **Both
  copy your project in again and discard every sandbox change that is not on your Mac**, so
  first make sure your Mac has everything you want from the sandbox.
- **The name is one `.bubbleignore` hides, or differs from a file on your Mac only in letter
  case.** Rename or remove it in the sandbox, then export again.
- **The sandbox holds two names that are the same file on the Mac** (`README.md` and
  `readme.md`). Rename or remove one of them in the sandbox, then export again.
- **The agent replaced a folder with a file or a symlink, and that folder on your Mac still
  holds a folder with no files in it.** Git cannot delete it as part of a patch. Delete the
  folder the message names, with any empty folders in it, then export again.

### The patch changes `.bubbleignore`

`.bubbleignore` decides which files on your Mac are copied into the sandbox. A patch from the
sandbox that adds, changes or deletes it could uncover files you hid, on the next copy.
Every export warns about such a patch, and `--apply` does not apply it.

**Fix:** write the patch with `bubble export -o <file>`, read what it does to
`.bubbleignore`, apply it yourself with `git apply <file>`, then run
`bubble export --pending=applied`.

### The last patch is not recorded

You applied the last patch by hand, and bubble does not know that yet. A plain export warns
about the same thing and still writes the patch, but that patch may not apply.

**Fix:** run `bubble export --pending=applied`, then export again.

## Compose

### The compose file differs

```
bubble: error: compose.yaml differs between the host project and the sandbox workspace (...)
```

**What it means:** the stack runs the copy in the sandbox workspace, which persists between
sessions, and bubble only starts it if it matches yours. One of the two was edited.

**Fix:** make the same edit inside `bubble shell`, bring the sandbox's version out with
`bubble export`, or run `bubble reset`.

### This compose file cannot run in the sandbox

```
bubble: error: this compose file cannot run in the sandbox (...). Fix these before retrying:
```

**What it means:** the file uses a setting that could reach outside the sandbox, or that a
file written by the agent could change. Each line names the service and the setting.

**Fix:** change the listed settings. See
[what a compose file can use](compose-networking.md#what-a-compose-file-can-use).

### Services are running outside gVisor

```
bubble: error: these compose services are running outside gVisor: ...
```

**What it means:** some of the stack's containers were started without gVisor, usually by an
older bubble.

**Fix:** run `bubble compose down`, then `bubble compose up`. Named volumes are kept.

### Services may see an empty folder

```
bubble: error: these compose services may see an empty folder in place of one they mount: ...
```

**What it means:** an earlier `bubble compose` command was probably interrupted while the stack was starting, so
the services run without your files.

**Fix:** run `bubble compose down`, then `bubble compose up`. Named volumes are kept. What the services wrote to
the empty folder is lost.

### The project network could not be recreated

**What it means:** an earlier `bubble compose down` left a network bridge behind in the VM. The message names
the bridge.

**Fix:** delete the bridge inside the VM, then try again. Nothing in the sandbox is lost, and other projects
are not affected:

```
limactl shell <vm> -- sudo ip link delete <bridge>
```

`<vm>` is `bubble-shared` for a project in the shared VM. For a project with its own VM, `bubble status` shows
the name.

For a project with its own VM, `bubble destroy` also helps, but **it deletes the sandbox with everything in
it.** Use it only if nothing else works, and export your work first.

## Known limits

- **macOS only.**
- **Slower programs.** gVisor costs some speed, most of all for programs that work with many small files.
- **Some Linux features are missing:** raw sockets, FUSE and `ptrace`, so debuggers such as `gdb` and
  `strace` may not work.
- **No terminal in `bubble run`.** Use `bubble shell` for programs that need one.
- **Sessions cannot be detached.** Closing the terminal ends the session. Your files are kept.
- **One sandbox per folder.** Moving or renaming your project's folder gives you a new, empty sandbox.

## Still stuck?

`bubble status --log` and `bubble ls` are safe to run at any time. If you cannot solve it, please
[open an issue](https://github.com/rawmind/bubble/issues) with the error message and the output of
`bubble --version`. Remove private details first.
