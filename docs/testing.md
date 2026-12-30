# Testing

How to run and write bubble's tests. You need this page only to change bubble.

- [Run the unit tests](#run-the-unit-tests)
- [Run the integration tests](#run-the-integration-tests)
- [Write a unit test](#write-a-unit-test)
- [Write an integration test](#write-an-integration-test)

## Run the unit tests

They need no VM and run anywhere, also in a bubble sandbox:

```
make test-race     # all Go tests, with the race detector
make test-skill    # the tests of the bubble-handoff skill
```

## Run the integration tests

They create real VMs, so they need a Mac with Lima. Keep about 30 GB of disk space free.

```
make test-integration                                                # all of them
bash tests/integration/run-all.sh ComposeLifecycle                   # the tests whose name matches
go vet -tags integration ./tests/...                                 # only check that they compile
```

The tests run in two groups side by side. Each group has a home folder of its own in `/tmp`, so your own
VMs and settings are not touched. The run stops if less than 4 GB of disk space is left.

To run them on GitHub, push your branch and start the workflow for it. It tests the pushed commit, and only
one run goes at a time:

```
gh workflow run integration.yml --ref <branch>
gh run list --workflow integration.yml --branch <branch> -L 1
```

If a run was killed, `bash tests/integration/run-isolated.sh --clean` deletes the VMs it left.

## Write a unit test

Put it next to the code, in `<file>_test.go`. Commands in the VM go through variables such as `runShellExec`
in `internal/vm/exec.go`. Replace them in the test, and put them back with `t.Cleanup`.

## Write an integration test

Add it to a file in `tests/integration` that starts with `//go:build integration`:

```go
func TestIntegration_MyFeature(t *testing.T) {
	requireRealVM(t)
	bin := buildBinary(t)
	proj := reusedProject(t)

	stdout, stderr, code := runBubbleRun(t, bin, proj, "", "--", "echo", "hello")
	require.Zero(t, code, stderr)
	require.Contains(t, stdout, "hello")
}
```

Choose the VM first, because creating one takes about a minute:

| The test needs | Use |
|---|---|
| A sandbox | `reusedProject(t)`. The VM is shared with other tests, and emptied first |
| The shared VM | `emptySharedVM(t)`, then a `scratchProject(t)` for each project |
| To create, break or delete a VM | `scratchProject(t)`, and delete the VM in `t.Cleanup` |

- Start the name with `TestIntegration_`. Tests of the shared VM start with `TestIntegration_Shared`.
- Emptying a VM removes its containers, volumes and project files, and nothing else. If the test changes
  anything else in the VM, such as `/etc`, undo it in `t.Cleanup`.
- Run bubble with `runBubble`, `runBubbleRun` or `enterShell`. They stop the test if bubble hangs.
- Make sure the test can fail. If it checks that something is blocked, also check that the same thing works
  without the block.
- New tests run in the first group. If the two groups no longer take about as long, change the pattern
  `second` in `tests/integration/run-all.sh`.
