package vm

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/preset"
)

// --- helpers ---------------------------------------------------------------

// stderrCapture swaps os.Stderr for a pipe (the pattern from
// cmd/bubble/main_test.go) and drains it in the background, so a test can read
// what has been written SO FAR — which is how the ordering claim "the notice is
// printed before buildImage runs" becomes assertable rather than assumed.
type stderrCapture struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	r, w   *os.File
	done   chan struct{}
	closed bool
}

func captureStderr(t *testing.T) *stderrCapture {
	t.Helper()

	r, w, err := os.Pipe()
	require.NoError(t, err)

	orig := os.Stderr
	os.Stderr = w

	c := &stderrCapture{r: r, w: w, done: make(chan struct{})}
	go func() {
		defer close(c.done)
		chunk := make([]byte, 4096)
		for {
			n, readErr := c.r.Read(chunk)
			if n > 0 {
				c.mu.Lock()
				c.buf.Write(chunk[:n])
				c.mu.Unlock()
			}
			if readErr != nil {
				return
			}
		}
	}()

	t.Cleanup(func() {
		os.Stderr = orig
		c.finish()
		_ = c.r.Close()
	})
	return c
}

// soFar is eventually consistent: the drain goroutine may not have copied the
// most recent write yet, so callers poll with require.Eventually.
func (c *stderrCapture) soFar() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// finish closes the write end and returns everything written.
func (c *stderrCapture) finish() string {
	if !c.closed {
		c.closed = true
		_ = c.w.Close()
		<-c.done
	}
	return c.soFar()
}

// stubEnsureExecs makes checkSentinel report a ready sandbox and lets buildImage
// run to completion without a Lima VM. Mirrors the stub pattern in
// TestBuildImage_StagesPresetScriptsAndWritesFourLineMarker.
func stubEnsureExecs(t *testing.T, cfg config.Config) {
	t.Helper()
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if joined == "sh -c "+sentinelCheckScript {
			return []byte("present\n"), nil
		}
		if strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser) || strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser) {
			return []byte("1001\n"), nil
		}
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }
}

func writeMarkerLines(t *testing.T, cfg config.Config, lines ...string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(),
		[]byte(strings.Join(lines, "\n")+"\n"), 0o644))
}

// --- rebuildNotice ---------------------------------------------------------

func TestRebuildNotice_UnknownMarkerKeepsGenericWording(t *testing.T) {
	require.Equal(t, rebuildNoticeGeneric, rebuildNotice(nil, false, []string{"claude-code"}),
		"with no trustworthy prior selection there is nothing to compare against")
	require.Equal(t, rebuildNoticeGeneric, rebuildNotice(nil, false, nil))
}

func TestRebuildNotice_UnchangedSelectionKeepsGenericWording(t *testing.T) {
	require.Equal(t, rebuildNoticeGeneric, rebuildNotice(nil, true, nil),
		"empty to empty: a marker-version bump or a Dockerfile change, not a selection change")
	require.Equal(t, rebuildNoticeGeneric, rebuildNotice([]string{}, true, []string{}))
	require.Equal(t, rebuildNoticeGeneric,
		rebuildNotice([]string{"claude-code", "cursor-agent"}, true, []string{"claude-code", "cursor-agent"}),
		"an edited preset file moves the hash without moving the selection")
}

func TestRebuildNotice_DropAllNamesPriorSelectionAndReRunFlags(t *testing.T) {
	got := rebuildNotice([]string{"claude-code", "cursor-agent"}, true, nil)

	require.NotEqual(t, rebuildNoticeGeneric, got, "the loud case must be distinguishable")
	require.Contains(t, got, "REMOVES all tool presets")
	require.Contains(t, got, "`claude-code, cursor-agent`")
	require.Contains(t, got, "--preset claude-code --preset cursor-agent")
	require.Contains(t, got, "Ctrl-C")
	require.Contains(t, got, "not deleted",
		"credentials survive — UAT confirmed the shared-mode source is unmounted, never deleted")
}

func TestRebuildNotice_AddingPresetsIsInformational(t *testing.T) {
	got := rebuildNotice([]string{}, true, []string{"claude-code"})

	require.Contains(t, got, "changed from none to `claude-code`",
		"quotedRefs renders the empty selection as the bare word `none`, so one format string serves both add-from-nothing and mutate")
	require.NotContains(t, got, "warning",
		"gaining tooling costs nothing — reserve the warning prefix for a loss")
}

func TestRebuildNotice_ReorderReportsBothSelections(t *testing.T) {
	got := rebuildNotice(
		[]string{"claude-code", "cursor-agent"}, true,
		[]string{"cursor-agent", "claude-code"})

	require.Contains(t, got, "from `claude-code, cursor-agent` to `cursor-agent, claude-code`",
		"install order is part of the selection (D-16), so a reorder is a real rebuild cause")
	require.NotContains(t, got, "warning", "an order change moves the hash but drops nothing")
}

func TestRebuildNotice_PartialDropNamesOnlyDroppedPresets(t *testing.T) {
	got := rebuildNotice(
		[]string{"claude-code", "cursor-agent"}, true,
		[]string{"claude-code"})

	require.Contains(t, got, "drops from the sandbox: `cursor-agent`")
	require.Contains(t, got, "--preset cursor-agent")
	require.Contains(t, got, "changed from `claude-code, cursor-agent` to `claude-code`")
	require.Equal(t, 1, strings.Count(got, "--preset"),
		"only the DROPPED refs get flags: re-inserting them into a changed selection has no single correct position, so the surviving preset must not be offered back")
}

// T-19-9-02: the re-run hint is a shell command line assembled from
// marker-derived text, so a ref the user could not paste verbatim is quoted.
func TestRebuildNotice_UserPresetPathIsShellQuotedInReRunHint(t *testing.T) {
	quoted := rebuildNotice([]string{"/Users/me/My Project/my-tool.yaml"}, true, nil)
	require.Contains(t, quoted, "--preset '/Users/me/My Project/my-tool.yaml'")

	bare := rebuildNotice([]string{"claude-code"}, true, nil)
	require.Contains(t, bare, "--preset claude-code")
	require.NotContains(t, bare, "--preset 'claude-code'",
		"a ref inside the safe charset stays paste-clean and unquoted")
}

// --- markerSelectionRefs ---------------------------------------------------

func TestMarkerSelectionRefs_MissingLegacyAndFourLineMarkers(t *testing.T) {
	t.Run("absent marker is unknown", func(t *testing.T) {
		cfg := testConfig(t)
		refs, known := markerSelectionRefs(cfg)
		require.False(t, known)
		require.Empty(t, refs)
	})

	t.Run("legacy two-line marker is unknown", func(t *testing.T) {
		cfg := testConfig(t)
		writeMarkerLines(t, cfg, "some-hash", "2026-08-08T00:00:00Z")
		refs, known := markerSelectionRefs(cfg)
		require.False(t, known, "a legacy marker degrades to today's generic wording, never to an error")
		require.Empty(t, refs)
	})

	t.Run("four-line marker with an empty selection is known and empty", func(t *testing.T) {
		cfg := testConfig(t)
		writeMarkerLines(t, cfg, "some-hash", "2026-08-08T00:00:00Z", "", "")
		refs, known := markerSelectionRefs(cfg)
		require.True(t, known, "an empty line 3 means 'built with no presets', which is knowledge")
		require.Len(t, refs, 0)
	})

	t.Run("four-line marker names its selection in order", func(t *testing.T) {
		cfg := testConfig(t)
		writeMarkerLines(t, cfg, "some-hash", "2026-08-08T00:00:00Z", "claude-code, cursor-agent", "")
		refs, known := markerSelectionRefs(cfg)
		require.True(t, known)
		require.Equal(t, []string{"claude-code", "cursor-agent"}, refs)
	})
}

// T-19-9-01: marker line 3 is hand-editable host state that this path now
// prints, so it goes through the same sanitizer `bubble status` uses.
func TestMarkerSelectionRefs_SanitizesMarkerDerivedText(t *testing.T) {
	cfg := testConfig(t)
	writeMarkerLines(t, cfg, "some-hash", "2026-08-08T00:00:00Z", "clau\x1b[31mde-code,\tcursor-agent", "")

	refs, known := markerSelectionRefs(cfg)
	require.True(t, known)
	require.Equal(t, []string{"claude-code", "cursor-agent"}, refs)
}

// --- wiring ----------------------------------------------------------------

func TestEnsureRunningAndReady_AnnouncesDropAllBeforeRebuilding(t *testing.T) {
	cfg := testConfig(t)
	claude, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)

	// The image on disk was built WITH claude-code; this launch names no preset.
	writeMarkerFor(t, cfg.ImageBuiltMarkerPath(), withPresets(cfg, claude))

	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	capture := captureStderr(t)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if joined == "sh -c "+sentinelCheckScript {
			return []byte("present\n"), nil
		}
		if strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser) || strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser) {
			return []byte("1001\n"), nil
		}
		return nil, nil
	}

	var noticeSeenDuringBuild bool
	runCopy = func(src, dst string) ([]byte, error) {
		// This runs inside buildImage — the notice must already be on stderr.
		if !noticeSeenDuringBuild {
			require.Eventually(t, func() bool {
				return strings.Contains(capture.soFar(), "REMOVES all tool presets")
			}, 2*time.Second, 5*time.Millisecond,
				"the warning must reach stderr BEFORE the multi-minute rebuild starts")
			noticeSeenDuringBuild = true
		}
		return nil, nil
	}

	require.NoError(t, ensureRunningAndReady(testVMName, cfg, true, true))
	require.True(t, noticeSeenDuringBuild, "buildImage must actually have run")

	out := capture.finish()
	require.Contains(t, out, "REMOVES all tool presets")
	require.Contains(t, out, "`claude-code`")
	require.Contains(t, out, "--preset claude-code")
}

// D-B: an observer (bubble compose/status) could not have expressed a --preset,
// so telling it to re-run with one is unfollowable advice.
func TestEnsureRunningAndReady_ObserverPathKeepsGenericWording(t *testing.T) {
	cfg := testConfig(t)
	claude, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)
	writeMarkerFor(t, cfg.ImageBuiltMarkerPath(), withPresets(cfg, claude))

	stubEnsureExecs(t, cfg)
	capture := captureStderr(t)

	require.NoError(t, ensureRunningAndReady(testVMName, cfg, true, false))

	require.Equal(t, rebuildNoticeGeneric+"\n", capture.finish())
}
