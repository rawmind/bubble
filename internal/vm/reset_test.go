package vm

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bubble/internal/config"
	"bubble/internal/network"
	"bubble/internal/subprocess"

	"github.com/stretchr/testify/require"
)

func TestResetWorkspace_DelegatesToPopulateWorkspace(t *testing.T) {
	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")
	cfg := syncWorkspaceTestConfig(t)

	projectDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, BubbleIgnoreFileName), []byte("node_modules/\n"), 0o644))

	stubResetLiveSessions(t, nil)
	pushArgs, pushCount, _ := stubResetVMCalls(t)

	require.NoError(t, ResetWorkspace(cfg.Name, cfg, projectDir, true))
	require.Equal(t, 1, *pushCount, "a confirmed reset must delegate to the copy primitive exactly once")

	require.Contains(t, *pushArgs, "--delete",
		"reset must inherit the delete flags that make the destination equal the filtered source")
	require.Contains(t, *pushArgs, "--delete-excluded")
	require.Contains(t, *pushArgs, "--exclude")
	require.Contains(t, *pushArgs, "node_modules/",
		"reset must honor .bubbleignore identically to first-run population")
	require.NotContains(t, *pushArgs, "rsync", "argv[0] rsync must be stripped; host rsync is exec'd directly")

	require.Equal(t, "lima-"+cfg.Name+":/home/lima/"+config.VMWorkspaceDir+"/", (*pushArgs)[len(*pushArgs)-1],
		"reset must target the project-scoped workspace destination")
}

func TestResetWorkspace_UnconfirmedRefuses(t *testing.T) {
	routeShellOutputToShellExec(t)
	cfg := syncWorkspaceTestConfig(t)

	stubResetLiveSessions(t, nil)
	stubResetVMCallsFatal(t, "an unconfirmed reset must return the confirmation sentinel before touching the VM")

	err := ResetWorkspace(cfg.Name, cfg, t.TempDir(), false)
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrResetNeedsConfirmation),
		"an unconfirmed reset must return the confirmation sentinel so the cli layer can own the prompt; got %v", err)
}

func TestResetWorkspace_RefusesUnderLiveSession(t *testing.T) {
	t.Run("a live session for this project refuses even when confirmed", func(t *testing.T) {
		cfg := syncWorkspaceTestConfig(t)
		stubResetLiveSessions(t, []string{cfg.Name})
		stubResetVMCallsFatal(t, "reset must not clobber a workspace while a session for this project is live")

		err := ResetWorkspace(cfg.Name, cfg, t.TempDir(), true)
		require.Error(t, err)
		require.False(t, errors.Is(err, ErrResetNeedsConfirmation),
			"the liveness refusal must win over the confirmation sentinel — the user needs the accurate error")
		require.Contains(t, err.Error(), "refusing to reset")
		require.Contains(t, err.Error(), "exit that session first")
	})

	t.Run("live sessions belonging only to sibling projects proceed", func(t *testing.T) {
		stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")
		cfg := syncWorkspaceTestConfig(t)
		stubResetLiveSessions(t, []string{"bubble-otherproj-ffffffffffffffff", "bubble-thirdproj-1111111111111111"})
		_, pushCount, _ := stubResetVMCalls(t)

		require.NoError(t, ResetWorkspace(cfg.Name, cfg, t.TempDir(), true))
		require.Equal(t, 1, *pushCount,
			"a live session in another project on the shared VM must not block this project's reset")
	})
}

func TestResetWorkspace_RefusesUnderRunningComposeStack(t *testing.T) {
	t.Run("a running stack for this project refuses even when confirmed", func(t *testing.T) {
		cfg := syncWorkspaceTestConfig(t)
		stubResetLiveSessions(t, nil)
		stubResetVMCallsFatal(t, "reset must not delete the bind-mount sources a running compose stack holds open")
		stubResetProjectContainers(t, []ContainerRow{
			{Project: network.ComposeProject(cfg.Name), Service: "db", Name: "db-1", Status: "Up 3 minutes"},
		}, nil)

		err := ResetWorkspace(cfg.Name, cfg, t.TempDir(), true)
		require.Error(t, err)
		require.False(t, errors.Is(err, ErrResetNeedsConfirmation),
			"the liveness refusal must win over the confirmation sentinel")
		require.Contains(t, err.Error(), "bubble: error:")
		require.Contains(t, err.Error(), "compose stack")
		require.Contains(t, err.Error(), "bubble compose down",
			"the refusal must name the one command that clears the blocker")
	})

	t.Run("stacks belonging only to sibling projects proceed", func(t *testing.T) {
		stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")
		cfg := syncWorkspaceTestConfig(t)
		stubResetLiveSessions(t, nil)
		_, pushCount, _ := stubResetVMCalls(t)
		stubResetProjectContainers(t, []ContainerRow{
			{Project: network.ComposeProject("bubble-otherproj-ffffffffffffffff"), Name: "web-1"},
			{Project: network.ComposeProject("bubble-thirdproj-1111111111111111"), Name: "api-1"},
		}, nil)

		require.NoError(t, ResetWorkspace(cfg.Name, cfg, t.TempDir(), true))
		require.Equal(t, 1, *pushCount,
			"a sibling project's stack in the shared VM must not block this project's reset")
	})
}

func TestResetWorkspace_RefusesUnderLiveExport(t *testing.T) {
	routeShellOutputToShellExec(t)
	t.Run("an in-flight export for this project refuses even when confirmed", func(t *testing.T) {
		cfg := syncWorkspaceTestConfig(t)
		stubResetLiveSessions(t, nil)
		stubResetProjectContainers(t, nil, nil)
		stubResetVMCallsFatal(t, "reset must not delete the tree an in-flight export is diffing")
		stubResetExportProbe(t, cfg.Name, "c0ffeec0ffee\n", nil)

		err := ResetWorkspace(cfg.Name, cfg, t.TempDir(), true)
		require.Error(t, err)
		require.False(t, errors.Is(err, ErrResetNeedsConfirmation))
		require.Contains(t, err.Error(), "bubble: error:")
		require.Contains(t, err.Error(), "export",
			"the refusal must name the in-flight export as the blocker")
		require.Contains(t, err.Error(), "finish",
			"the remedy for an export is waiting for it, not stopping anything")
	})

	t.Run("exports belonging only to sibling projects proceed", func(t *testing.T) {
		stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")
		cfg := syncWorkspaceTestConfig(t)
		stubResetLiveSessions(t, nil)
		stubResetProjectContainers(t, nil, nil)
		_, pushCount, _ := stubResetVMCalls(t)
		stubResetExportProbe(t, "bubble-otherproj-ffffffffffffffff", "deadbeef\n", nil)

		require.NoError(t, ResetWorkspace(cfg.Name, cfg, t.TempDir(), true))
		require.Equal(t, 1, *pushCount,
			"a sibling project's export in the shared VM must not block this project's reset")
	})
}

func TestGuardAgainstLiveResetClobber_PredicateOrder(t *testing.T) {
	routeShellOutputToShellExec(t)
	cfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer"}
	allStacks := []ContainerRow{{Project: network.ComposeProject(cfg.Name)}}

	t.Run("a live session wins over a running stack and an in-flight export", func(t *testing.T) {
		stubResetLiveSessions(t, []string{cfg.Name})
		stubResetProjectContainers(t, allStacks, nil)
		stubResetVMCallsFatal(t, "the gate must refuse without touching the workspace")
		stubResetExportProbe(t, cfg.Name, "c0ffee\n", nil)

		err := guardAgainstLiveResetClobber(cfg.Name, cfg)
		require.Error(t, err)
		require.Contains(t, err.Error(), "exit that session first",
			"a session refusal must not be masked by a stack refusal — the user needs the accurate remedy")
		require.NotContains(t, err.Error(), "bubble compose down")
	})

	t.Run("a running stack wins over an in-flight export", func(t *testing.T) {
		stubResetLiveSessions(t, nil)
		stubResetProjectContainers(t, allStacks, nil)
		stubResetVMCallsFatal(t, "the gate must refuse without touching the workspace")
		stubResetExportProbe(t, cfg.Name, "c0ffee\n", nil)

		err := guardAgainstLiveResetClobber(cfg.Name, cfg)
		require.Error(t, err)
		require.Contains(t, err.Error(), "bubble compose down")
	})

	t.Run("nothing live passes the gate", func(t *testing.T) {
		stubResetLiveSessions(t, nil)
		stubResetProjectContainers(t, nil, nil)
		stubResetVMCallsFatal(t, "the gate must not touch the workspace")
		stubResetExportProbe(t, "bubble-otherproj-ffffffffffffffff", "deadbeef\n", nil)

		require.NoError(t, guardAgainstLiveResetClobber(cfg.Name, cfg))
	})
}

func TestGuardAgainstLiveResetClobber_PropagatesEveryPredicateError(t *testing.T) {
	cfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer"}

	t.Run("the container listing", func(t *testing.T) {
		stubResetLiveSessions(t, nil)
		stubResetVMCallsFatal(t, "a failed listing must abort the reset, not license it")
		stubResetProjectContainers(t, nil, subprocess.WrapExitError("Failed to list containers", []byte("boom"), fakeExitError(1)))

		err := guardAgainstLiveResetClobber(cfg.Name, cfg)
		require.Error(t, err)
		require.Contains(t, err.Error(), "Failed to list containers",
			"an unreadable container listing must not be read as `no stack is running`")
	})

	t.Run("the export probe", func(t *testing.T) {
		stubResetLiveSessions(t, nil)
		stubResetProjectContainers(t, nil, nil)
		stubResetVMCallsFatal(t, "a failed probe must abort the reset, not license it")
		stubResetExportProbe(t, cfg.Name, "", fakeExitError(1))

		err := guardAgainstLiveResetClobber(cfg.Name, cfg)
		require.Error(t, err)
		require.Contains(t, err.Error(), "export",
			"an unreadable export probe must not be read as `no export is running`")
	})
}

func captureResetDest(t *testing.T, cfg config.Config, projectDir string) string {
	t.Helper()
	pushArgs, pushCount, _ := stubResetVMCalls(t)
	require.NoError(t, ResetWorkspace(SharedVMName, cfg, projectDir, true))
	require.Equal(t, 1, *pushCount)
	return (*pushArgs)[len(*pushArgs)-1]
}

func TestResetWorkspace_SharedDestIsPerProject(t *testing.T) {
	stageFakeLimaSSHConfig(t, SharedVMName)
	cfgA := sharedSyncTestConfig(t, "bubble-alpha-1111111111111111")
	cfgB := sharedSyncTestConfig(t, "bubble-beta-2222222222222222")
	stubResetLiveSessions(t, nil)

	destA := captureResetDest(t, cfgA, t.TempDir())
	destB := captureResetDest(t, cfgB, t.TempDir())

	require.Equal(t, "lima-"+SharedVMName+":/home/lima/workspace/bubble-alpha-1111111111111111/", destA)
	require.Equal(t, "lima-"+SharedVMName+":/home/lima/workspace/bubble-beta-2222222222222222/", destB)
	require.NotEqual(t, destA, destB, "distinct projects must never share a reset destination")
}

func TestGuardAgainstLiveResetClobber_RefusesOnlyForSameProjectLabel(t *testing.T) {
	routeShellOutputToShellExec(t)
	orig := listLiveSessions
	t.Cleanup(func() { listLiveSessions = orig })

	cfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000", ContainerdUser: "wanderer"}
	stubResetProjectContainers(t, nil, nil)
	stubResetVMCallsFatal(t, "the gate must decide from the liveness listings alone")
	stubResetExportProbe(t, "bubble-otherproj-ffffffffffffffff", "deadbeef\n", nil)

	listLiveSessions = func(vmName string) ([]string, error) {
		return []string{cfg.Name}, nil
	}
	err := guardAgainstLiveResetClobber("bubble-testshell-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "refusing to reset")
	require.Contains(t, err.Error(), "exit that session first")

	listLiveSessions = func(vmName string) ([]string, error) {
		return []string{"bubble-otherproj-ffffffffffffffff", "bubble-thirdproj-1111111111111111"}, nil
	}
	require.NoError(t, guardAgainstLiveResetClobber("bubble-testshell-0000000000000000", cfg),
		"a live session belonging to a different project on the shared VM must not false-trigger the guard")

	listLiveSessions = func(vmName string) ([]string, error) {
		return nil, nil
	}
	require.NoError(t, guardAgainstLiveResetClobber("bubble-testshell-0000000000000000", cfg),
		"no live sessions means the reset is safe")
}

func TestResetWorkspace_WritesMarkerExactlyOnce(t *testing.T) {
	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")
	cfg := syncWorkspaceTestConfig(t)

	stubResetLiveSessions(t, nil)
	_, pushCount, sentinelPuts := stubResetVMCalls(t)

	require.NoError(t, ResetWorkspace(cfg.Name, cfg, t.TempDir(), true))
	require.Equal(t, 1, *pushCount, "a confirmed reset copies the host tree exactly once")
	require.Equal(t, 1, *sentinelPuts,
		"a reset that copies without marking leaves the populated-but-unmarked pair the next entry reads as needing population, and that population is an unconfirmed deleting copy")
}

func TestResetWorkspace_MarkerNotWrittenWhenCopyFails(t *testing.T) {
	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")
	cfg := syncWorkspaceTestConfig(t)

	stubResetLiveSessions(t, nil)
	_, _, sentinelPuts := stubResetVMCalls(t)

	origPush := runRsyncPush
	t.Cleanup(func() { runRsyncPush = origPush })
	runRsyncPush = func(args ...string) ([]byte, error) {
		return []byte("rsync failed"), fakeExitError(23)
	}

	err := ResetWorkspace(cfg.Name, cfg, t.TempDir(), true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to sync project into sandbox")
	require.Contains(t, err.Error(), "rsync failed",
		"the copy's own error must surface unchanged rather than being replaced by a marker-write error")
	require.Equal(t, 0, *sentinelPuts,
		"marking a half-copied tree as durable makes the next entry resume from it instead of finishing the population")
}

func TestResetThenEntryPerformsNoSecondCopy(t *testing.T) {
	routeShellOutputToShellExec(t)
	origExec := runShellExec
	origPush := runRsyncPush
	origProbe := probeWorkspaceState
	origRead := workspaceSyncSentinelPresent
	origWrite := writeWorkspaceSyncSentinel
	stubClearSentinel(t)
	t.Cleanup(func() {
		runShellExec = origExec
		runRsyncPush = origPush
		probeWorkspaceState = origProbe
		workspaceSyncSentinelPresent = origRead
		writeWorkspaceSyncSentinel = origWrite
	})

	stageFakeLimaSSHConfig(t, "bubble-testshell-0000000000000000")
	cfg := syncWorkspaceTestConfig(t)
	projectDir := t.TempDir()

	stubResetLiveSessions(t, nil)

	marked := false
	probeWorkspaceState = func(vmName string, cfg config.Config, workspaceDest string) (workspaceState, error) {
		return workspacePopulated, nil
	}
	workspaceSyncSentinelPresent = func(vmName string, cfg config.Config) (bool, error) { return marked, nil }
	writeWorkspaceSyncSentinel = func(vmName string, cfg config.Config) error {
		marked = true
		return nil
	}

	pushCount := 0
	runRsyncPush = func(args ...string) ([]byte, error) {
		pushCount++
		return []byte(""), nil
	}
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

	require.NoError(t, ResetWorkspace(cfg.Name, cfg, projectDir, true))
	require.NoError(t, ensureWorkspacePopulated(cfg.Name, cfg, projectDir))

	require.Equal(t, 1, pushCount,
		"the entry after a reset must copy nothing — anything the user or an agent produced between the two would be deleted")
}

func TestGuardAgainstLiveResetClobber_PropagatesListError(t *testing.T) {
	orig := listLiveSessions
	t.Cleanup(func() { listLiveSessions = orig })

	listLiveSessions = func(vmName string) ([]string, error) {
		return nil, subprocess.WrapExitError("Failed to list live shared sessions", []byte("boom"), fakeExitError(1))
	}
	cfg := config.Config{MainRepo: "proj", Name: "bubble-testshell-0000000000000000"}
	err := guardAgainstLiveResetClobber("bubble-testshell-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to list live shared sessions")
}
