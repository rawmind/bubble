//go:build integration

package integration

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

func TestIntegration_RealSandbox(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		out, err := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", err, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	wsCmd, wsWant := okSignal("WSSYNCED")
	firstShell := enterShell(t, bin, proj, "test -f ~/bubble/README-scratch.txt && "+wsCmd)
	require.NotContains(t, firstShell, "exit status 23",
		"first bubble shell must build the image without the Dockerfile-copy exit-23 failure")
	require.NotContains(t, firstShell, "Failed to copy Dockerfile into VM", firstShell)
	require.Contains(t, firstShell, wsWant,
		"the project must be synced into the sandbox workspace and a shell must run there: %s", firstShell)

	t.Run("RsyncChgrp_RepeatShellSucceeds", func(t *testing.T) {
		okCmd, okWant := okSignal("REPEATOK")
		out := enterShell(t, bin, proj, okCmd)
		lower := strings.ToLower(out)
		require.NotContains(t, lower, "operation not permitted",
			"a repeat bubble shell must not fail with the rsync chgrp permission error: %s", out)
		require.NotContains(t, lower, "failed to sync project into sandbox", out)
		require.Contains(t, out, okWant,
			"a second bubble shell invocation must complete and drop into a working shell: %s", out)
	})

	t.Run("CredentialPersistence_ClaudeJSONSurvivesAcrossSessions", func(t *testing.T) {
		wroteCmd, wroteWant := okSignal("WROTECRED")
		wrote := enterShellWithArgs(t, bin, proj,
			`printf '{"oauthAccount":{"marker":"BUBBLECRED42"}}' > ~/.claude.json && `+wroteCmd,
			"--preset", "claude-code")
		require.Contains(t, wrote, wroteWant,
			"writing ~/.claude.json inside the sandbox must succeed: %s", wrote)

		okCmd, okWant := okSignal("CREDPERSISTED")
		badCmd, badWant := okSignal("CREDLOST")
		read := enterShellWithArgs(t, bin, proj,
			`grep -q BUBBLECRED42 ~/.claude.json && `+okCmd+` || `+badCmd,
			"--preset", "claude-code")
		require.Contains(t, read, okWant,
			"~/.claude.json (Claude Code's oauthAccount identity) must persist into a new session — reproduces: %s", read)
		require.NotContains(t, read, badWant, read)

		gone := enterShell(t, bin, proj,
			`[ -e ~/.claude.json ] && `+okCmd+` || `+badCmd)
		require.Contains(t, gone, badWant,
			"a bare relaunch declares no credential paths, so ~/.claude.json must NOT be mounted into it: %s", gone)
	})

	t.Run("ClaudeSettings_SeededOnceAndEditsPersist", func(t *testing.T) {
		okCmd, okWant := okSignal("SETTINGSOK")
		seeded := enterShellWithArgs(t, bin, proj,
			`grep -qxF '{"tui": "default"}' ~/.claude/settings.json && printf '{"tui": "fullscreen"}' > ~/.claude/settings.json && `+okCmd,
			"--preset", "claude-code")
		require.Contains(t, seeded, okWant, "a new sandbox must start with the classic renderer setting and let it be changed: %s", seeded)

		kept := enterShellWithArgs(t, bin, proj,
			`grep -qF fullscreen ~/.claude/settings.json && `+okCmd,
			"--preset", "claude-code")
		require.Contains(t, kept, okWant, "a changed setting must survive the next session: %s", kept)
	})

	t.Run("Export_InSandboxCommitExportsAndIsIdempotent", func(t *testing.T) {
		okCmd, okWant := okSignal("COMMITOK")
		failCmd, failWant := okSignal("COMMITFAIL")
		committed := enterShell(t, bin, proj,
			`cd ~/bubble && echo agentchange-EXPORTMARK > agent_file.txt && git add -A && git commit -q -m sandboxcommit && `+okCmd+` || `+failCmd)
		require.Contains(t, committed, okWant,
			"committing inside the sandbox must succeed: %s", committed)
		require.NotContains(t, committed, failWant, committed)

		_ = os.Remove(cfg.PatchFilePath())

		out1, err1 := runBubble(t, bin, proj, "export")
		t.Logf("bubble export #1 (err=%v):\n%s", err1, out1)
		if entries, derr := os.ReadDir(cfg.OutputDir()); derr == nil {
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Logf("output dir %s contains: %v", cfg.OutputDir(), names)
		} else {
			t.Logf("output dir %s unreadable: %v", cfg.OutputDir(), derr)
		}
		require.NoError(t, err1,
			"bubble export must succeed after an in-sandbox commit (HEAD-mismatch fix), not hard-error: %s", out1)

		patch, rerr := os.ReadFile(cfg.PatchFilePath())
		require.NoError(t, rerr, "export must produce a patch file at %s (export said: %s)", cfg.PatchFilePath(), out1)
		require.Contains(t, string(patch), "agentchange-EXPORTMARK",
			"the exported patch must contain the change committed inside the sandbox")

		applyOut, applyErr := hostGit(t, proj, "apply", "--check", cfg.PatchFilePath())
		require.NoError(t, applyErr, "the exported patch must apply cleanly on the host: %s", applyOut)

		out2, err2 := runBubble(t, bin, proj, "export")
		t.Logf("bubble export #2 (err=%v):\n%s", err2, out2)
		require.NoError(t, err2,
			"a second consecutive bubble export must also succeed — guards the repeat-export idempotency that a stale patch file once broke: %s", out2)
	})
}
