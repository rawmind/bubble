//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

func TestIntegration_SharedRealSandbox(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		destroySharedBestEffort(t, bin, proj)
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	firstCmd, firstWant := okSignal("SHAREDSYNCED")
	firstShell := enterSharedShell(t, bin, proj, "test -f ~/bubble/README-scratch.txt && "+firstCmd)
	firstLower := strings.ToLower(firstShell)
	require.NotContains(t, firstLower, "operation not permitted",
		"first bubble shell --shared must not fail with the rsync chgrp permission error: %s", firstShell)
	require.NotContains(t, firstLower, "failed to sync project into sandbox", firstShell)
	require.Contains(t, firstShell, firstWant,
		"the project must sync into the shared VM workspace and a shell must run there: %s", firstShell)

	const resyncMarker = "newfile-RESYNCMARK.txt"
	require.NoError(t, os.WriteFile(filepath.Join(proj, resyncMarker), []byte("shared resync marker\n"), 0o644))
	out, gerr := hostGit(t, proj, "add", "-A")
	require.NoError(t, gerr, out)
	out, gerr = hostGit(t, proj, "commit", "-q", "-m", "add shared resync marker")
	require.NoError(t, gerr, out)

	t.Run("SharedRsyncPath_RepeatShellResyncsNewFile", func(t *testing.T) {
		okCmd, okWant := okSignal("SHAREDREPEATOK")
		out := enterSharedShell(t, bin, proj, "test -f ~/bubble/"+resyncMarker+" && "+okCmd)
		lower := strings.ToLower(out)
		require.NotContains(t, lower, "operation not permitted",
			"a repeat bubble shell --shared must not fail with the rsync set-times permission error: %s", out)
		require.NotContains(t, lower, "failed to sync project into sandbox", out)
		require.Contains(t, out, okWant,
			"a second bubble shell --shared must re-sync and expose the newly-added host file — the --rsync-path=sudo rsync fix: %s", out)
	})
}
