# Export

Export brings the agent's work from the sandbox back to your Mac. Until you do it, nothing in your
project changes.

- [The usual way](#the-usual-way)
- [What is in the patch](#what-is-in-the-patch)
- [Apply a patch yourself](#apply-a-patch-yourself)
- [Several repos](#several-repos)
- [Safety checks](#safety-checks)

## The usual way

Run these on your Mac, in the project's folder:

```
bubble export --dry-run     # list what changed, write nothing
bubble export --apply       # change your files
```

`--apply` never commits. Check the result with `git diff`, then commit it yourself. The next export
starts from there and contains only newer changes.

To read the whole change before it touches your files:

```
bubble export -o ~/agent.patch
```

> **Review before you run anything.** A patch can change scripts, tests or build files that your Mac
> runs later.

## What is in the patch

| | In the patch? |
|---|---|
| Files the agent changed, added or deleted | Yes |
| New files that git ignores, such as `node_modules` | No |
| Changes to files that git ignores, such as `.env` | **No.** Copy them by hand if you need them |
| Files hidden by `.bubbleignore` | No |
| Commits, other branches and stashes made in the sandbox | No, only the files as they are now |

A renamed file shows up as one deleted and one new file.

## Apply a patch yourself

Without options, `bubble export` writes the patch to
`~/.config/bubble/output/<sandbox>/changes.patch`. If you apply a patch with git instead of
`--apply`, tell bubble right afterwards, before you edit those files:

```
git apply ~/agent.patch
bubble export --pending=applied
```

Otherwise the next export contains the same changes again.

## Several repos

If you added [writable repos](workspaces.md#add-other-repos), export writes one patch for each.

```
bubble export --apply                # all writable repos
bubble export --repo client --apply  # only one
```

With `--apply`, bubble checks every patch first. If one of them does not fit, no repo is changed.
Read-only repos are never exported. With more than one writable repo, `-o` and `--stdout` need
`--repo <name>`.

## Safety checks

`--apply` changes nothing if:

- **The patch does not fit your files.** Your files changed in the same place. Write the patch to a file
  and merge it by hand.
- **It would delete a file that git cannot restore,** because you never committed it or changed it since.
  Commit it first, or add `--allow-delete`.
- **It changes `.bubbleignore`.** That could uncover files you had hidden. Review that patch and apply it
  yourself.

Every export, not only `--apply`, stops if a new file would land on one of yours that was never copied into
the sandbox.

If export stops with an error, look it up in [Troubleshooting](troubleshooting.md#export).

All options are listed under [Commands](commands.md#bubble-export).
