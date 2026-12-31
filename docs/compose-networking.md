# Compose

If your project needs a database or another service, bubble can run your compose file in the sandbox.

- [Start and stop](#start-and-stop)
- [The compose file must match](#the-compose-file-must-match)
- [What a compose file can use](#what-a-compose-file-can-use)
- [Several projects in one VM](#several-projects-in-one-vm)

## Start and stop

1. Start the sandbox once with your presets, for example `bubble shell --preset claude-code`, then leave it
   with `exit`.
2. On your Mac, in the project's folder, run `bubble compose up`.
3. Open the sandbox again. It now reaches each service by its name, for example `db:5432`.

A shell that was open before the services started cannot reach them. Close it and open a new one.

```
bubble compose up             # start all services
bubble compose ps             # see what is running
bubble compose logs -f db     # follow the log of one service
bubble compose restart db     # restart one service
bubble compose down           # stop them; data is kept
bubble compose down -v        # stop them and delete the data
```

Services run in the VM, not on your Mac, and with the same protection as the agent. You do not need Docker.

## The compose file must match

bubble runs the compose file from the sandbox, but only if it is the same as the one on your Mac. This stops
the agent from changing what runs without you knowing.

If they differ, bring the agent's version out with [`bubble export`](export.md), make the same edit on both
sides, or run `bubble reset`.

## What a compose file can use

Most files with ready-made images work. bubble refuses settings that could reach outside the sandbox:

| Refused | Use instead |
|---|---|
| `build` | A ready-made `image` |
| `privileged`, `cap_add`, `devices`, `network_mode`, `pid`, `ipc`, `security_opt` and similar | Leave them out |
| `extends`, `include`, `secrets`, `configs` | Write the settings into the one file |
| Paths outside the project, and `..` in paths | Paths inside the project |
| Variables like `${PORT}` in `ports`, `volumes` and `env_file` | The value itself |
| Volumes with `driver_opts`, or a driver other than `local` | A plain named volume |

Variables still work elsewhere, for example in `image` and `environment`. bubble names every setting it
refuses, so you can fix them all at once.

<details>
<summary>The rarer rules</summary>

- Service settings must be on an allowed list. A refused setting is refused even when it is `false`.
- Volume entries that can be read in two ways are refused: names with one letter, a colon inside a path,
  control characters, and variables.
- YAML tags such as `!!str`, and files with more than one YAML document, are refused.
- Labels reserved for the container runtime and for bubble are refused.
- Logging works only with `json-file`, `max-size` and `max-file`.
- A service gets exactly the folder or file that bubble checked, even if the agent swaps it for a link later.
  If you replace a mounted file or folder, run `bubble compose restart` so that the service sees the new one.
- Only folders and regular files can be mounted, not sockets or pipes. An `env_file` can be up to 1 MiB.
- If a service started by bubble 0.6.1 or older still mounts a project folder, `bubble compose restart` refuses the
  whole project, even if you name another service. Run `bubble compose up` once.
- `external` of a volume must be `true` or `false`.

</details>

## Several projects in one VM

Projects in the shared VM each have their own services, network and data. `bubble compose down` stops only
those of the current project.

Two things are shared, so they must be different in each project: **published ports** and
**`container_name`**. bubble checks both before it starts, and tells you which project uses them.

A project can use only its own volumes. If a volume name with `name:` or `external: true` belongs to another
project, or was made by hand, bubble does not start the services.

Problems? See [Troubleshooting](troubleshooting.md#compose).
