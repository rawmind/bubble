package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/vm"
)

func TestPrintLogs_BuildLog(t *testing.T) {
	t.Run("surfaces build.log alongside setup.log when present", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		cfg, err := config.New("bubble-testlog-0000000000000000")
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o700))
		require.NoError(t, os.WriteFile(cfg.SetupLogPath(), []byte("setup transcript body\n"), 0o600))
		require.NoError(t, os.WriteFile(cfg.BuildLogPath(), []byte("build transcript body\n"), 0o600))

		var out bytes.Buffer
		printLogs(&out, cfg, "bubble-testlog-0000000000000000", "stopped")

		got := out.String()
		require.Contains(t, got, cfg.BuildLogPath(), "build.log path header must appear")
		require.Contains(t, got, "build transcript body", "build.log content must be printed")
		require.Contains(t, got, cfg.SetupLogPath(), "setup.log path header must still appear")
		require.Contains(t, got, "setup transcript body", "setup.log content must still be printed")
	})

	t.Run("silently skips build.log when absent", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		cfg, err := config.New("bubble-testlog-1111111111111111")
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(cfg.SandboxDir, 0o700))
		require.NoError(t, os.WriteFile(cfg.SetupLogPath(), []byte("setup only\n"), 0o600))

		var out bytes.Buffer
		printLogs(&out, cfg, "bubble-testlog-1111111111111111", "stopped")

		got := out.String()
		require.NotContains(t, got, cfg.BuildLogPath(), "absent build.log must produce no header")
		require.Contains(t, got, cfg.SetupLogPath(), "setup.log must still be surfaced")
	})
}

func stubStatusCompose(t *testing.T, state string, containers func(string) ([]vm.ContainerRow, error), net func(string, string) (bool, error)) {
	t.Helper()

	origPre, origNewCfg, origInspect, origLive, origImg, origProv, origMarker, origExists, origNet, origCont, origSel :=
		checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists, netExists, listVMContainers, imageMarkerSelection
	t.Cleanup(func() {
		checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists, netExists, listVMContainers, imageMarkerSelection =
			origPre, origNewCfg, origInspect, origLive, origImg, origProv, origMarker, origExists, origNet, origCont, origSel
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	perProjectVMExists = func(string) (bool, error) { return false, nil }
	inspectVM = func(string) (vm.Instance, error) { return vm.Instance{State: state}, nil }
	listLiveSessions = func(string) ([]string, error) { return nil, nil }
	imageExists = func(string, config.Config) (bool, error) { return true, nil }
	isProvisioned = func(string) (bool, error) { return true, nil }
	imageMarkerCur = func(string, config.Config) (bool, error) { return true, nil }
	imageMarkerSelection = func(config.Config) (string, error) { return "", nil }
	netExists = net
	listVMContainers = containers
}

func noCompose(string) ([]vm.ContainerRow, error) { return nil, nil }
func noNetwork(string, string) (bool, error)      { return false, nil }

func statusLines(t *testing.T) []string {
	t.Helper()
	out, err := execRoot(t, []string{"status"})
	require.NoError(t, err)
	return strings.Split(strings.TrimRight(out, "\n"), "\n")
}

func labelIndex(t *testing.T, lines []string, label string) int {
	t.Helper()
	for i, l := range lines {
		if strings.HasPrefix(l, label) {
			return i
		}
	}
	t.Fatalf("no line starting with %q in:\n%s", label, strings.Join(lines, "\n"))
	return -1
}

// D-08 fixes the position, not just the presence: the readout sits between
// `Marker current:` and `Own session live:`.
func TestStatusCmd_PresetsLine(t *testing.T) {
	stubStatusCompose(t, "running", noCompose, noNetwork)
	imageMarkerSelection = func(config.Config) (string, error) {
		return "claude-code, /abs/path/my-agent.yaml", nil
	}

	lines := statusLines(t)
	i := labelIndex(t, lines, "Presets:")

	require.Contains(t, lines[i], "claude-code")
	require.Contains(t, lines[i], "/abs/path/my-agent.yaml")
	require.Greater(t, i, labelIndex(t, lines, "Marker current:"), "the readout follows Marker current:")
	require.Less(t, i, labelIndex(t, lines, "Own session live:"), "and precedes Own session live:")

	joined := strings.Join(lines, "\n")
	require.Equal(t, 1, strings.Count(joined, "Presets:"), "exactly one readout line, no per-preset detail block (D-06/D-08)")
}

// A toolless sandbox is the default under D-10, so blank would read as a bug.
func TestStatusCmd_PresetsLineEmptyPrintsNone(t *testing.T) {
	stubStatusCompose(t, "running", noCompose, noNetwork)
	imageMarkerSelection = func(config.Config) (string, error) { return "", nil }

	lines := statusLines(t)
	require.Regexp(t, `^Presets:\s+none$`, lines[labelIndex(t, lines, "Presets:")])
}

// Follows the marker read's existing failure posture: status never fails
// because a marker is missing or malformed.
func TestStatusCmd_PresetsLineReadErrorPrintsNone(t *testing.T) {
	stubStatusCompose(t, "running", noCompose, noNetwork)
	imageMarkerSelection = func(config.Config) (string, error) { return "", errors.New("marker unreadable") }

	lines := statusLines(t)
	require.Regexp(t, `^Presets:\s+none$`, lines[labelIndex(t, lines, "Presets:")])
}

// T-19-16: a tab or control character in a preset path must not shift the
// tabwriter's columns for the rest of the readout.
func TestStatusCmd_PresetsLineSanitized(t *testing.T) {
	const hostile = "claude-code\tInjected:\tvalue\x1b[31m\x07, /p/\nMode:\tfake"

	stubStatusCompose(t, "running", noCompose, noNetwork)

	// A benign render of the same readout, for line-count comparison below.
	// Taken through the same stub so HOME and every path-bearing line match.
	imageMarkerSelection = func(config.Config) (string, error) { return "claude-code", nil }
	benign := statusLines(t)

	imageMarkerSelection = func(config.Config) (string, error) { return hostile, nil }
	lines := statusLines(t)
	i := labelIndex(t, lines, "Presets:")

	// The tab half of T-19-16, asserted on the VALUE rather than on the rendered
	// line. `require.NotContains(lines[i], "\t")` cannot fail: tabwriter has
	// already converted every tab to padding spaces by the time the test sees
	// the output, so that assertion passed even with sanitizeInline replaced by
	// sanitizeField. What must actually hold is that the cell handed to the
	// tabwriter carries no tab, because a tab there is an extra tabwriter cell.
	require.NotContains(t, sanitizeInline(hostile), "\t",
		"a tab in the cell opens an extra tabwriter column")
	require.NotContains(t, sanitizeInline(hostile), "\n",
		"a newline in the cell ends the row and forges the next one")

	require.NotContains(t, lines[i], "\x1b", "ANSI escapes are stripped")
	require.NotContains(t, lines[i], "\x07")
	require.Contains(t, lines[i], "claude-code")

	// The newline half, asserted against the whole readout rather than against
	// one label bubble happened to guess: a hostile value must not add a line.
	require.Len(t, lines, len(benign), "a hostile value must not forge a readout row")
	for _, l := range lines {
		require.False(t, strings.HasPrefix(l, "Injected:"), "a hostile value must not forge a readout row")
	}
	require.Equal(t, 1, countPrefixed(lines, "Mode:"), "a hostile value must not forge a second Mode: row")
}

func countPrefixed(lines []string, prefix string) int {
	n := 0
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

// RESEARCH Pitfall 2 at the CLI layer. `bubble status` must consult the
// HYDRATING observer (vm.ImageMarkerIsCurrent, which reads marker lines 3 and 4
// back before recomputing), not a check that recomputes against the empty
// selection newConfig(name) hands it — that is the whole of the bug, and its
// red state is `Marker current: no` forever on every preset-built sandbox.
//
// The behavioral half lives in internal/vm (TestImageMarkerHydration_StatusPath
// and TestImageMarkerHydration_CustomDockerfile), because writing a genuine
// preset-built marker needs the vm package's hash internals. This half pins the
// wiring: the seam really is bound to the hydrating observer, it is called with
// the resolved VM name, and its answer reaches the readout.
func TestStatusCmd_MarkerCurrentWithPresets(t *testing.T) {
	require.Equal(t,
		reflect.ValueOf(vm.ImageMarkerIsCurrent).Pointer(),
		reflect.ValueOf(imageMarkerCur).Pointer(),
		"status must use the hydrating observer, not a currency check that recomputes against an empty selection")

	stubStatusCompose(t, "running", noCompose, noNetwork)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	name, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)

	var gotVMName string
	imageMarkerCur = func(vmName string, cfg config.Config) (bool, error) {
		gotVMName = vmName
		return true, nil
	}
	imageMarkerSelection = func(config.Config) (string, error) { return "claude-code, cursor-agent", nil }

	lines := statusLines(t)
	require.Equal(t, name, gotVMName, "the currency check must be asked about the VM status resolved")
	require.Regexp(t, `^Marker current:\s+yes$`, lines[labelIndex(t, lines, "Marker current:")])
	require.Contains(t, lines[labelIndex(t, lines, "Presets:")], "claude-code, cursor-agent")
}

// The readout must not cost a VM round-trip, and must not add a flag.
func TestStatusCmd_ReadOnlyInvariant(t *testing.T) {
	stubStatusCompose(t, "running", noCompose, noNetwork)

	var selCalls int
	imageMarkerSelection = func(cfg config.Config) (string, error) {
		selCalls++
		// The seam receives only a config: there is no VM name to reach for
		// and no shell exec available on this path.
		require.NotEmpty(t, cfg.ImageBuiltMarkerPath())
		return "claude-code", nil
	}

	lines := statusLines(t)
	require.Equal(t, 1, selCalls, "the marker is read exactly once per status invocation")
	require.Contains(t, lines[labelIndex(t, lines, "Presets:")], "claude-code")

	// No --preset flag on statusCmd: status reports what the image was built
	// from, which is by construction the honest answer (D-09).
	require.Nil(t, statusCmd.Flags().Lookup("preset"))

	// And the real seam is a pure host-side read, needing no VM at all.
	t.Setenv("HOME", t.TempDir())
	cfg, err := config.New("bubble-statusro-0000000000000000")
	require.NoError(t, err)
	sel, err := vm.ImageMarkerSelection(cfg)
	require.NoError(t, err, "an absent marker is not an error")
	require.Empty(t, sel)
}

// The unexported reader on the vm side, exercised through the exported seam.
func TestImageMarkerSelection_ReadsLineThree(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg, err := config.New("bubble-statussel-0000000000000000")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))

	cases := []struct {
		name   string
		marker string
		want   string
	}{
		{"four-line marker", "h\nts\nclaude-code, cursor-agent\n/tmp/My.Dockerfile\n", "claude-code, cursor-agent"},
		{"empty selection", "h\nts\n\n\n", ""},
		{"legacy two-line marker", "h\nts\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(tc.marker), 0o644))
			got, err := vm.ImageMarkerSelection(cfg)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func currentComposeProject(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	require.NoError(t, err)
	name, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)
	return strings.TrimSuffix(vm.ProjectNetworkName(name), "_default")
}

func TestStatus_ComposeBlock_RunningServices(t *testing.T) {
	proj := currentComposeProject(t)

	stubStatusCompose(t, "running",
		func(string) ([]vm.ContainerRow, error) {
			return []vm.ContainerRow{
				{Project: proj, Service: "redis", Name: "n1", Image: "redis:7", Status: "Up (healthy)", Ports: "0.0.0.0:6379->6379/tcp"},
				{Project: proj, Service: "api", Name: "n2", Image: "api:1", Status: "Up", Ports: "0.0.0.0:8080->8080/tcp"},
				{Project: "someotherproject", Service: "web", Name: "n3", Image: "web:1", Status: "Up", Ports: ""},
				{Session: "bubble-other-0000000000000000", Name: "n4", Image: "debian:bookworm-slim", Status: "Up", Ports: ""},
			}, nil
		},
		func(string, string) (bool, error) { return false, nil },
	)

	out, err := execRoot(t, []string{"status"})
	require.NoError(t, err)
	require.Regexp(t, `Compose:\s+2 running`, out, "summary must count only this project's compose services")
	require.Contains(t, out, "redis")
	require.Contains(t, out, "Up (healthy)")
	require.Contains(t, out, "api")
	require.NotContains(t, out, "->", "the status Compose block must not print published ports (asymmetry vs bubble ls)")
	require.NotContains(t, out, "someotherproject", "a sibling stack's services must not leak into this project's Compose block")
}

func TestStatus_ComposeBlock_None(t *testing.T) {
	stubStatusCompose(t, "running",
		func(string) ([]vm.ContainerRow, error) {
			return []vm.ContainerRow{
				{Project: "someotherproject", Service: "web", Name: "n3", Image: "web:1", Status: "Up", Ports: ""},
				{Session: "bubble-other-0000000000000000", Name: "n4", Image: "debian:bookworm-slim", Status: "Up", Ports: ""},
			}, nil
		},
		func(string, string) (bool, error) { return false, nil },
	)

	out, err := execRoot(t, []string{"status"})
	require.NoError(t, err)
	require.Regexp(t, `Compose:\s+none`, out, "a running VM with zero matching compose services renders none")
}

func TestStatus_ComposeBlock_Unknown(t *testing.T) {
	stubStatusCompose(t, "running",
		func(string) ([]vm.ContainerRow, error) {
			return nil, errors.New("nerdctl unreachable")
		},
		func(string, string) (bool, error) { return false, nil },
	)

	out, err := execRoot(t, []string{"status"})
	require.NoError(t, err, "a container-query failure must never abort status")
	require.Regexp(t, `Compose:\s+unknown`, out, "a failed container query degrades the Compose block to unknown")
}

func TestStatus_ComposeNetworkRelabel_Adjacent(t *testing.T) {
	proj := currentComposeProject(t)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	name, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)

	stubStatusCompose(t, "running",
		func(string) ([]vm.ContainerRow, error) {
			return []vm.ContainerRow{
				{Project: proj, Service: "redis", Name: "n1", Image: "redis:7", Status: "Up (healthy)", Ports: ""},
			}, nil
		},
		func(string, string) (bool, error) { return true, nil },
	)

	out, err := execRoot(t, []string{"status"})
	require.NoError(t, err)
	require.Contains(t, out, vm.ProjectNetworkName(name))
	require.Contains(t, out, "(attached)")
	require.Equal(t, 1, strings.Count(out, "Compose network:"), "exactly one relabeled network line carries the value")

	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	for _, l := range lines {
		require.False(t, strings.HasPrefix(l, "Network:"), "the old Network: label must be gone after relabel")
	}

	ci, ni := -1, -1
	for i, l := range lines {
		if strings.HasPrefix(l, "Compose network:") {
			ni = i
		} else if strings.HasPrefix(l, "Compose:") {
			ci = i
		}
	}
	require.NotEqual(t, -1, ci, "the Compose summary line must be present")
	require.NotEqual(t, -1, ni, "the Compose network line must be present")
	require.Greater(t, ni, ci, "the Compose network line renders after the Compose block")
	for _, l := range lines[ci+1 : ni] {
		require.True(t, strings.HasPrefix(l, "  "), "only indented compose service rows may sit between the Compose summary and the Compose network line (adjacency)")
	}
}
