# Compose parser comparison

bubble checks a compose file, then nerdctl reads it again with its own parser. If the two read
the file differently, a setting can pass bubble's checks and still reach nerdctl. This tool looks
for such files.

```
make test-compose-parser
bash tests/composeparser/run.sh 1000000 42    # number of files, seed
```

No VM is needed. Each run uses a random seed and prints it; pass the same seed and number of files
to repeat a run. It fails if bubble accepts a file that nerdctl reads as something unsafe, and
prints the shortest example of each kind.

## How it works

1. `generate.go` writes odd compose files and `.env` files.
2. `TestComposeParserCases` in `internal/vm` runs bubble's own rewrite and checks on each file.
3. `judge.go` loads the accepted files with nerdctl's parser, builds the `nerdctl run` arguments
   and reads them with nerdctl's own option and `-v` parsers. It reports a missing gVisor or
   `no-new-privileges` setting, an unexpected option, network, log option or reserved label, and
   any mount or `env_file` that bubble did not check.

## Limits

- It finds nothing outside what the generator can write. A clean run is not a proof.
- Nothing is started, so it does not cover what containerd or gVisor do later, or a file the agent
  swaps for a symlink after the check.
- The nerdctl version is the one in `go.mod`. `run.sh` warns when Lima installs another one.

## Updating nerdctl

```
cd tests/composeparser
go get github.com/containerd/nerdctl/v2@<version>
go mod tidy -e
```

`-e` is needed because one of nerdctl's test-only modules cannot be downloaded.
