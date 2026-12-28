# Security

## Reporting a vulnerability

Please do not open a public issue. Report it privately on GitHub: open the
[Security tab](https://github.com/rawmind/bubble/security) and choose **Report a
vulnerability**. If you would rather not use GitHub, write to bubble@devs.team.

Please include:

- the bubble version (`bubble --version`), the macOS version, and whether the Mac is Intel or
  Apple silicon
- what an attacker could do, and what they need to have first
- steps to reproduce it, or a proof of concept

Please leave real credentials and private code out of the report. You will get a reply
where you sent the report, and we will agree with you on when to publish the details. If you would like to be
credited, say so in the report.

## Supported versions

Only the latest release gets security fixes.

## What counts as a vulnerability

bubble treats everything inside the sandbox as untrusted. These are examples of problems we
want to hear about:

- code in the sandbox reaching the host, or reading or changing host files
- one project's sandbox reading another project's files or credentials
- `bubble export` writing outside the chosen path, or running code from the sandbox on the host
- files excluded by `.bubbleignore`, or host files outside the project, ending up in the sandbox,
  other than files that a built-in preset or one of your own names under `copy:`
- the `bubble-handoff` skill applying a patch without approval when its own rules say it must ask

## What does not

These are known and documented limits:

- Project files are copied into the sandbox, including any secrets in them that
  `.bubbleignore` does not exclude.
- Presets and custom Dockerfiles run arbitrary code inside the VM when the image is built. Only
  use ones you trust.
- Anything in the sandbox can read and use the keys you give it with `git-ssh` or `copy:`.
- A patch from the sandbox can contain harmful changes. Review it before you apply it or run
  the result.
- Output printed by a sandboxed agent is untrusted, and may try to mislead a person or another
  agent that reads it.

Vulnerabilities in Lima, gVisor, containerd or nerdctl themselves should go to those projects.
If the way bubble uses them causes the problem, write to us.

See [Security](docs/security.md) for what is protected, [Known limits](docs/troubleshooting.md#known-limits),
and [Architecture](docs/architecture.md) for how the isolation works.
