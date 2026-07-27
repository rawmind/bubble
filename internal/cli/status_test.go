package cli

import (
	"bytes"
	"errors"
	"os"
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

	origPre, origNewCfg, origInspect, origLive, origImg, origProv, origMarker, origExists, origNet, origCont :=
		checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists, netExists, listVMContainers
	t.Cleanup(func() {
		checkPreflight, newConfig, inspectVM, listLiveSessions, imageExists, isProvisioned, imageMarkerCur, perProjectVMExists, netExists, listVMContainers =
			origPre, origNewCfg, origInspect, origLive, origImg, origProv, origMarker, origExists, origNet, origCont
	})

	t.Setenv("HOME", t.TempDir())

	checkPreflight = func() error { return nil }
	newConfig = config.New
	perProjectVMExists = func(string) (bool, error) { return false, nil }
	inspectVM = func(string) (vm.Instance, error) { return vm.Instance{State: state}, nil }
	listLiveSessions = func(string) ([]string, error) { return nil, nil }
	imageExists = func(string, config.Config) (bool, error) { return true, nil }
	isProvisioned = func(string) (bool, error) { return true, nil }
	imageMarkerCur = func(config.Config) (bool, error) { return true, nil }
	netExists = net
	listVMContainers = containers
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
