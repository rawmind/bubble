package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/naming"
	"bubble/internal/vm"
)

func stubLs(t *testing.T, vms func() ([]vm.FleetVM, error), containers func(string) ([]vm.ContainerRow, error)) {
	t.Helper()

	origPre, origVMs, origCont := checkPreflight, listBubbleVMs, listVMContainers
	t.Cleanup(func() {
		checkPreflight = origPre
		listBubbleVMs = origVMs
		listVMContainers = origCont
	})
	checkPreflight = func() error { return nil }
	listBubbleVMs = vms
	listVMContainers = containers

	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
}

func TestLs_PopulatedFleet(t *testing.T) {
	stubLs(t,
		func() ([]vm.FleetVM, error) {
			return []vm.FleetVM{
				{Name: vm.SharedVMName, Mode: "shared", State: "running", CPUs: "4", Memory: "32.4 GiB"},
			}, nil
		},
		func(string) ([]vm.ContainerRow, error) {
			return []vm.ContainerRow{
				{Project: "bubble-x-abc123", Service: "redis", Name: "bubble-x-abc123-redis-1", Image: "redis:7", Status: "Up (healthy)", Ports: "0.0.0.0:6379->6379/tcp"},
				{Session: "bubble-x-abc123", Name: "bubble-session-zzz", Image: "debian:bookworm-slim", Status: "Up", Ports: ""},
			}, nil
		},
	)

	out, err := execRoot(t, []string{"ls"})
	require.NoError(t, err)
	require.Contains(t, out, "bubble-shared")
	require.Contains(t, out, "running")
	require.Contains(t, out, "4 CPU / 32.4 GiB")
	require.Contains(t, out, "bubble-x-abc123", "the compose-project heading must render verbatim")
	require.Contains(t, out, "redis:7")
	require.Contains(t, out, "Up (healthy)")
	require.Contains(t, out, "0.0.0.0:6379->6379/tcp")
	require.Contains(t, out, "session", "the session group heading must render")
	require.Contains(t, out, "debian:bookworm-slim")
}

func TestLs_EmptyFleet(t *testing.T) {
	stubLs(t,
		func() ([]vm.FleetVM, error) { return nil, nil },
		func(string) ([]vm.ContainerRow, error) {
			t.Fatalf("listVMContainers must not be called when the fleet is empty")
			return nil, nil
		},
	)

	out, err := execRoot(t, []string{"ls"})
	require.NoError(t, err)
	require.Equal(t, "No bubbles found.\n", out)
}

func TestLs_StoppedVM(t *testing.T) {
	var containersCalled bool
	stubLs(t,
		func() ([]vm.FleetVM, error) {
			return []vm.FleetVM{
				{Name: "bubble-myproj-abc123", Mode: "per-project", State: "stopped", CPUs: "8", Memory: "16000MiB"},
			}, nil
		},
		func(string) ([]vm.ContainerRow, error) {
			containersCalled = true
			return nil, nil
		},
	)

	out, err := execRoot(t, []string{"ls"})
	require.NoError(t, err)
	require.Contains(t, out, "stopped")
	require.False(t, containersCalled, "a stopped VM cannot be enumerated — listVMContainers must not be called")
	require.NotContains(t, out, "(container info unavailable)")

	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	require.Len(t, lines, 1, "a stopped VM renders its header row only, no children")
}

func TestLs_ContainerQueryFails(t *testing.T) {
	stubLs(t,
		func() ([]vm.FleetVM, error) {
			return []vm.FleetVM{
				{Name: vm.SharedVMName, Mode: "shared", State: "running", CPUs: "4", Memory: "32.4 GiB"},
			}, nil
		},
		func(string) ([]vm.ContainerRow, error) {
			return nil, errors.New("nerdctl unreachable")
		},
	)

	out, err := execRoot(t, []string{"ls"})
	require.NoError(t, err, "a per-VM container query failure must never be fatal")
	require.Contains(t, out, "(container info unavailable)")
	require.Contains(t, out, "bubble-shared")
}

func TestLs_FleetQueryFails(t *testing.T) {
	stubLs(t,
		func() ([]vm.FleetVM, error) {
			return nil, errors.New("limactl unavailable")
		},
		func(string) ([]vm.ContainerRow, error) { return nil, nil },
	)

	_, err := execRoot(t, []string{"ls"})
	require.Error(t, err, "a failure of the fleet enumeration itself must exit non-zero")
}

func TestLs_ReadOnly(t *testing.T) {
	var vmsCalls, containerCalls int
	stubLs(t,
		func() ([]vm.FleetVM, error) {
			vmsCalls++
			return []vm.FleetVM{
				{Name: vm.SharedVMName, Mode: "shared", State: "running", CPUs: "4", Memory: "32.4 GiB"},
			}, nil
		},
		func(string) ([]vm.ContainerRow, error) {
			containerCalls++
			return nil, nil
		},
	)

	_, err := execRoot(t, []string{"ls"})
	require.NoError(t, err)
	require.Equal(t, 1, vmsCalls, "the fleet is read exactly once via the read-only listBubbleVMs seam")
	require.Equal(t, 1, containerCalls, "containers are read once per running VM via the read-only listVMContainers seam")
}

func TestLs_OrderingAndMarker(t *testing.T) {
	origPre, origVMs, origCont := checkPreflight, listBubbleVMs, listVMContainers
	t.Cleanup(func() {
		checkPreflight = origPre
		listBubbleVMs = origVMs
		listVMContainers = origCont
	})
	checkPreflight = func() error { return nil }

	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	t.Chdir(cwd)

	current, err := naming.NameWithPostfix(cwd)
	require.NoError(t, err)
	require.Less(t, current, "bubble-zzzzzzzzzzzzzzzzzzzz-ffffffffffffffff", "test precondition: current sorts before the last VM")

	listBubbleVMs = func() ([]vm.FleetVM, error) {
		return []vm.FleetVM{
			{Name: vm.SharedVMName, Mode: "shared", State: "stopped", CPUs: "4", Memory: "8 GiB"},
			{Name: current, Mode: "per-project", State: "stopped", CPUs: "2", Memory: "4 GiB"},
			{Name: "bubble-zzzzzzzzzzzzzzzzzzzz-ffffffffffffffff", Mode: "per-project", State: "stopped", CPUs: "2", Memory: "4 GiB"},
		}, nil
	}
	listVMContainers = func(string) ([]vm.ContainerRow, error) {
		t.Fatalf("stopped VMs must not be enumerated")
		return nil, nil
	}

	out, err := execRoot(t, []string{"ls"})
	require.NoError(t, err)

	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	require.Len(t, lines, 3)
	require.Contains(t, lines[0], "bubble-shared")
	require.True(t, strings.HasPrefix(lines[0], "  "), "bubble-shared is pinned first and is not current here")
	require.Contains(t, lines[1], current)
	require.True(t, strings.HasPrefix(lines[1], "* "), "the current project's VM carries the leading marker")
	require.Contains(t, lines[2], "bubble-zzzzzzzzzzzzzzzzzzzz-ffffffffffffffff")
	require.True(t, strings.HasPrefix(lines[2], "  "), "non-current VMs are prefixed with two spaces")
}
