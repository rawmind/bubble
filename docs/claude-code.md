# Claude Code handoff

With this skill, Claude Code on your Mac can give a task to a second Claude in the sandbox, then bring back
its work for you to review.

## Install

In a copy of the bubble repo, run:

```
skills/claude/install.sh
```

This adds the skill to `~/.claude/skills/bubble-handoff`, and permission rules to your Claude settings. It needs `jq`
(`brew install jq`).

| Option | Meaning |
|---|---|
| `--no-settings` | Do not change your settings, only print the rules |
| `--no-auto-apply` | Always ask before applying a patch |

## Use it

In Claude Code on your Mac, in your project, ask for example:

> Hand this off to bubble: fix the failing date tests.

Claude then:

1. **Checks** what the project needs in the sandbox, and suggests a preset for each missing tool.
2. **Asks** which tests and checks the agent should run.
3. **Runs** the agent in the sandbox. You approve this step.
4. **Reviews** the patch and tells you what it found.
5. **Applies** it after you approve. For [low-risk patches](#patches-applied-without-asking) it does not ask.
   Nothing is committed.

## Patches applied without asking

Claude may apply low-risk patches by itself: changes only to plain text and source files of a few types,
such as Markdown, Go, C, CSS and SQL.

It always asks for anything that could run by itself or change how your project is built, such as
JavaScript, TypeScript, Python, scripts, dependencies, settings and instructions for AI agents.

**Low risk does not mean safe.** Stop development servers and test watchers first, because they run changed
files at once. To be asked every time, install with `--no-auto-apply`.

## Limits

- **Each handoff copies your project in again.** Work in the sandbox that you have not exported is deleted.
- Commit your changes first. The skill does not start while `git status` shows any.
- The skill does not work when the sandbox has [writable added repos](workspaces.md#add-other-repos).
- The installer blocks Claude on your Mac from changing the skill, even if text from the sandbox tells it to.
  With `--no-settings` you must add that rule yourself.
