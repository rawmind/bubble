package vm

import (
	"errors"
	"os"
	"strings"
	"testing"

	"bubble/internal/config"
	"bubble/internal/network"

	"github.com/stretchr/testify/require"
)

func stubClearSentinel(t *testing.T) *int {
	t.Helper()
	orig := clearWorkspaceSyncSentinel
	t.Cleanup(func() { clearWorkspaceSyncSentinel = orig })
	calls := 0
	clearWorkspaceSyncSentinel = func(string, config.Config) error { calls++; return nil }
	return &calls
}

func stubResetLiveSessions(t *testing.T, labels []string) {
	t.Helper()
	orig := listLiveSessions
	t.Cleanup(func() { listLiveSessions = orig })
	listLiveSessions = func(vmName string) ([]string, error) { return labels, nil }
}

func stubResetProjectContainers(t *testing.T, rows []ContainerRow, err error) {
	t.Helper()
	orig := listProjectContainers
	t.Cleanup(func() { listProjectContainers = orig })
	listProjectContainers = func(vmName string) ([]ContainerRow, error) { return rows, err }
}

func exportProbeLabel(args []string) (string, bool) {
	const want = "label=" + exportLabelKey + "="
	for _, a := range args {
		if strings.HasPrefix(a, want) {
			return strings.TrimPrefix(a, want), true
		}
	}
	return "", false
}

func stubResetExportProbe(t *testing.T, liveProject, ids string, err error) {
	t.Helper()
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })
	runShellExec = func(name string, args ...string) ([]byte, error) {
		if label, ok := exportProbeLabel(args); ok {
			if err != nil {
				return []byte("boom"), err
			}
			if label == liveProject {
				return []byte(ids), nil
			}
			return []byte(""), nil
		}
		return orig(name, args...)
	}
}

func stubResetVMCalls(t *testing.T) (pushArgs *[]string, pushCount *int, sentinelPuts *int) {
	t.Helper()
	routeShellOutputToShellExec(t)
	origExec := runShellExec
	origPush := runRsyncPush
	origWrite := writeWorkspaceSyncSentinel
	stubClearSentinel(t)
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
		writeWorkspaceSyncSentinel = origWrite
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[0] == "sh" && args[1] == "-c" && args[2] == "echo $HOME":
			return []byte("/home/lima\n"), nil
		case len(args) >= 1 && args[0] == "mkdir":
			return []byte(""), nil
		case len(args) >= 2 && args[0] == "sudo" && args[1] == "chown":
			return []byte(""), nil
		case isLivenessProbe(args):
			return []byte(""), nil
		case strings.HasSuffix(args[len(args)-1], "_limited"):
			return []byte("no such network"), errors.New("exit status 1")
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	var captured []string
	count := 0
	runRsyncPush = func(args ...string) ([]byte, error) {
		count++
		captured = args
		return []byte(""), nil
	}

	marks := 0
	writeWorkspaceSyncSentinel = func(vmName string, cfg config.Config) error {
		marks++
		return nil
	}
	return &captured, &count, &marks
}

func isLivenessProbe(args []string) bool {
	return len(args) >= 3 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "ps"
}

func stubResetVMCallsFatal(t *testing.T, why string) {
	t.Helper()
	origExec := runShellExec
	origPush := runRsyncPush
	origWrite := writeWorkspaceSyncSentinel
	stubClearSentinel(t)
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
		writeWorkspaceSyncSentinel = origWrite
	})
	runShellExec = func(name string, args ...string) ([]byte, error) {
		if isLivenessProbe(args) {
			return []byte(""), nil
		}
		t.Fatalf("%s (runShellExec %v)", why, args)
		return nil, nil
	}
	runRsyncPush = func(args ...string) ([]byte, error) {
		t.Fatalf("%s (runRsyncPush %v)", why, args)
		return nil, nil
	}
	writeWorkspaceSyncSentinel = func(vmName string, cfg config.Config) error {
		t.Fatalf("%s (writeWorkspaceSyncSentinel)", why)
		return nil
	}
}

func TestProjectScopedKeysNeverCollide(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	const digestA = "1111111111111111"
	const digestB = "2222222222222222"
	cfgA, err := config.New("bubble-proj-" + digestA)
	require.NoError(t, err)
	cfgB, err := config.New("bubble-proj-" + digestB)
	require.NoError(t, err)

	const guestHome = "/home/lima"
	keysFor := func(cfg config.Config) map[string]string {
		return map[string]string{
			"workspace path":       guestHome + "/" + workspaceRelPathFor(SharedVMName, cfg),
			"marker path":          workspaceSentinelPathFor(guestHome, cfg),
			"sandbox directory":    cfg.SandboxDir,
			"session label":        cfg.Name,
			"compose project name": network.ComposeProject(cfg.Name),
		}
	}

	keysA, keysB := keysFor(cfgA), keysFor(cfgB)
	require.Len(t, keysA, 5)

	for key, valA := range keysA {
		valB, ok := keysB[key]
		require.True(t, ok)
		require.NotEqual(t, valA, valB, "%s must differ between two projects", key)
		require.Contains(t, valA, digestA, "%s must carry the full digest verbatim", key)
		require.Contains(t, valB, digestB, "%s must carry the full digest verbatim", key)
	}

	require.Equal(t, cfgA.Name, network.ComposeProject(cfgA.Name),
		"the compose transform must be the identity for the alphabet a sandbox name is drawn from")
}

func TestLiveSessionForProject_MatchesLabelByteForByte(t *testing.T) {
	cfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000"}

	stubResetLiveSessions(t, []string{"bubble-otherproj-ffffffffffffffff", cfg.Name})
	live, err := liveSessionForProject(cfg.Name, cfg)
	require.NoError(t, err)
	require.True(t, live)

	stubResetLiveSessions(t, []string{
		" " + cfg.Name,
		cfg.Name + "-x",
		"BUBBLE-TESTSHELL-0000000000000000",
		"bubble-testshell-0000000000000001",
	})
	live, err = liveSessionForProject(cfg.Name, cfg)
	require.NoError(t, err)
	require.False(t, live,
		"on the shared VM the session list carries every bound project's label, and only an exact match is this project's own session")

	stubResetLiveSessions(t, nil)
	live, err = liveSessionForProject(cfg.Name, cfg)
	require.NoError(t, err)
	require.False(t, live)
}

func TestGuardAgainstLiveCatchUpClobber_RemediatesForEntryNotReset(t *testing.T) {
	routeShellOutputToShellExec(t)
	cfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000"}

	stubResetProjectContainers(t, nil, nil)
	stubResetExportProbe(t, "bubble-otherproj-ffffffffffffffff", "deadbeef\n", nil)

	stubResetLiveSessions(t, []string{cfg.Name})
	err := guardAgainstLiveCatchUpClobber(cfg.Name, cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble: error:")
	require.NotContains(t, err.Error(), "refusing to reset",
		"a user entering a shell must not be told how to unblock a reset they did not run")
	require.Contains(t, err.Error(), "bubble export",
		"the user must be told how to keep the live session's work before the upgrade copy discards it")

	stubResetLiveSessions(t, []string{"bubble-otherproj-ffffffffffffffff"})
	require.NoError(t, guardAgainstLiveCatchUpClobber(cfg.Name, cfg),
		"a sibling project's session on the shared VM must not block this project's entry")
}

func TestGuardAgainstLiveCatchUpClobber_CoversEveryResetPredicate(t *testing.T) {
	cfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000"}

	orig := livenessPredicates
	t.Cleanup(func() { livenessPredicates = orig })

	const sentinel = "fourth-kind-of-long-lived-work-9d2f7a1c"

	quiet := func(vmName string, cfg config.Config) (bool, error) { return false, nil }

	tableWithFourthRow := func() {
		extended := append(orig[:len(orig):len(orig)], orig[0])
		for i := range extended[:len(orig)] {
			extended[i].live = quiet
		}
		extended[len(orig)].live = func(vmName string, cfg config.Config) (bool, error) { return true, nil }
		extended[len(orig)].refusal = "bubble: error: refusing to reset — " + sentinel
		extended[len(orig)].catchUpRemedy = "the workspace — " + sentinel
		livenessPredicates = extended
	}

	t.Run("the reset guard refuses on an injected fourth predicate", func(t *testing.T) {
		tableWithFourthRow()

		err := guardAgainstLiveResetClobber(cfg.Name, cfg)
		require.Error(t, err)
		require.Contains(t, err.Error(), sentinel)
	})

	t.Run("the catch-up guard refuses on the same injected fourth predicate", func(t *testing.T) {
		tableWithFourthRow()

		err := guardAgainstLiveCatchUpClobber(cfg.Name, cfg)
		require.Error(t, err,
			"a predicate the reset obeys and the catch-up copy does not is a deletion the reset refuses and the entry performs")
		require.Contains(t, err.Error(), sentinel,
			"the catch-up guard must read the shared table, not a private list that happens to agree with it today")
	})

	t.Run("every row carries both messages", func(t *testing.T) {
		livenessPredicates = orig
		for i, predicate := range livenessPredicates {
			require.NotEmpty(t, predicate.refusal, "row %d has no reset refusal", i)
			require.NotEmpty(t, predicate.catchUpRemedy, "row %d has no catch-up remedy", i)
		}
	})

	t.Run("each row produces its own catch-up message", func(t *testing.T) {
		messages := map[string]bool{}
		for i := range orig {
			only := append(orig[:0:0], orig...)
			for j := range only {
				if j == i {
					only[j].live = func(vmName string, cfg config.Config) (bool, error) { return true, nil }
					continue
				}
				only[j].live = quiet
			}
			livenessPredicates = only

			err := guardAgainstLiveCatchUpClobber(cfg.Name, cfg)
			require.Error(t, err, "row %d reports live and must be refused", i)
			require.NotEqual(t, catchUpRefusalPrefix, err.Error(),
				"row %d produced the bare prefix — a sentence that names no remedy reads as a complete one", i)
			require.NotContains(t, err.Error(), "refusing to reset",
				"row %d tells a user who ran an entry how to unblock a reset they did not run", i)
			messages[err.Error()] = true
		}
		require.Len(t, messages, len(orig),
			"two rows share a catch-up message, so one of them names a remedy that does not resolve it")
	})
}

func TestGuardAgainstLiveCatchUpClobber_SessionRefusalIsTheShippedString(t *testing.T) {
	cfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000"}

	stubResetLiveSessions(t, []string{cfg.Name})
	stubResetProjectContainers(t, nil, nil)
	stubResetExportProbe(t, "bubble-otherproj-ffffffffffffffff", "", nil)

	err := guardAgainstLiveCatchUpClobber(cfg.Name, cfg)
	require.Error(t, err)
	require.Equal(t,
		"bubble: error: no completed copy is recorded for this sandbox's workspace (it was created by an older bubble, or the last copy was interrupted), and copying the host project in again would overwrite the workspace a live bubble session for this directory is using — run `bubble export` on the host first if it holds work worth keeping, then exit that session and re-run",
		err.Error(),
		"this string is quoted verbatim in docs/troubleshooting.md and paraphrased in README.md; a user searching for what they saw must find it")
}

func TestPopulateWorkspace_InterruptedCopyLeavesNoStaleMarker(t *testing.T) {
	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")
	cfg := syncWorkspaceTestConfig(t)
	stubResetVMCalls(t)

	marked := true
	clearWorkspaceSyncSentinel = func(string, config.Config) error { marked = false; return nil }
	writeWorkspaceSyncSentinel = func(string, config.Config) error { marked = true; return nil }
	runRsyncPush = func(args ...string) ([]byte, error) {
		require.False(t, marked, "the old marker must be gone before the copy starts deleting files")
		return []byte("connection reset"), fakeExitError(12)
	}

	require.Error(t, populateWorkspace(lockFor(cfg), cfg.Name, cfg, t.TempDir()))
	require.False(t, marked, "a half-copied workspace must not read as complete")
}

func TestPopulateWorkspace_FailureBeforeCopyingKeepsTheMarker(t *testing.T) {
	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")
	cfg := syncWorkspaceTestConfig(t)
	stubResetVMCalls(t)
	clearWorkspaceSyncSentinel = func(string, config.Config) error {
		t.Fatal("an untouched workspace must not be marked unfinished")
		return nil
	}
	require.NoError(t, os.Remove(cfg.RunUserIDsCachePath()))

	require.ErrorContains(t, populateWorkspace(lockFor(cfg), cfg.Name, cfg, t.TempDir()), "UID/GID")
}

func TestLiveExportForProject_IgnoresStderr(t *testing.T) {
	orig := runShellOutput
	t.Cleanup(func() { runShellOutput = orig })
	stdout := ""
	runShellOutput = func(string, ...string) ([]byte, []byte, error) {
		return []byte(stdout), []byte("level=warning msg=noise\n"), nil
	}
	cfg := syncWorkspaceTestConfig(t)

	live, err := liveExportForProject(cfg.Name, cfg)
	require.NoError(t, err)
	require.False(t, live)

	stdout = "abc123\n"
	live, err = liveExportForProject(cfg.Name, cfg)
	require.NoError(t, err)
	require.True(t, live)
}

func TestResetRefusal_NamesTheLeftoverContainer(t *testing.T) {
	for name, tc := range map[string]struct {
		listing string
		hinted  bool
	}{
		"plain":     {"bubble-x-run-abc123\n", true},
		"not plain": {"bubble-x-run-abc123\n$(touch pwned)\n", false},
		"none":      {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := syncWorkspaceTestConfig(t)
			stubResetLiveSessions(t, []string{cfg.Name})
			orig := runShellExec
			t.Cleanup(func() { runShellExec = orig })
			runShellExec = func(_ string, args ...string) ([]byte, error) {
				require.Contains(t, args, "label=bubble.session="+cfg.Name)
				return []byte(tc.listing), nil
			}
			err := guardAgainstLiveResetClobber("vm0", cfg)
			require.ErrorContains(t, err, resetSessionRefusal)
			if tc.hinted {
				require.ErrorContains(t, err, "Its container: bubble-x-run-abc123")
				require.ErrorContains(t, err, "`limactl shell vm0 -- sudo nerdctl rm -f bubble-x-run-abc123`")
			} else {
				require.NotContains(t, err.Error(), "nerdctl rm")
			}
		})
	}
}
