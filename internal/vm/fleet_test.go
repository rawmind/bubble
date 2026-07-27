package vm

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func withRunListAllOverride(t *testing.T, rl func() ([]byte, error)) {
	t.Helper()

	orig := runListAll
	t.Cleanup(func() {
		runListAll = orig
	})
	runListAll = rl
}

func TestListBubbleInstances_HappyPath(t *testing.T) {
	withRunListAllOverride(t, func() ([]byte, error) {
		return []byte(`{"name":"bubble-shared","status":"Running","cpus":4,"memory":34788605952,"disk":64424509440,"config":{"cpus":4,"memory":"9999MiB","disk":"10GiB"}}
{"name":"docker","status":"Running","cpus":2,"memory":1073741824,"disk":1073741824}
`), nil
	})

	fleet, err := ListBubbleInstances()
	require.NoError(t, err)
	require.Len(t, fleet, 1, "only the bubble- prefixed instance is returned")
	require.Equal(t, "bubble-shared", fleet[0].Name)
	require.Equal(t, "shared", fleet[0].Mode)
	require.Equal(t, "running", fleet[0].State)
	require.Equal(t, "4", fleet[0].CPUs)
	require.Equal(t, "32.4 GiB", fleet[0].Memory)
}

func TestListBubbleInstances_StoppedSizing(t *testing.T) {
	withRunListAllOverride(t, func() ([]byte, error) {
		return []byte(`{"name":"bubble-myproj-abc123","status":"Stopped","cpus":0,"memory":0,"disk":0,"config":{"cpus":8,"memory":"16000MiB","disk":"50GiB"}}
`), nil
	})

	fleet, err := ListBubbleInstances()
	require.NoError(t, err)
	require.Len(t, fleet, 1)
	require.Equal(t, "stopped", fleet[0].State)
	require.Equal(t, "per-project", fleet[0].Mode)
	require.Equal(t, "8", fleet[0].CPUs, "stopped VM CPUs come from config.cpus, not the zeroed top-level")
	require.Equal(t, "16000MiB", fleet[0].Memory, "stopped VM memory comes from config.memory")
	require.NotEmpty(t, fleet[0].CPUs)
	require.NotEmpty(t, fleet[0].Memory)
}

func TestListBubbleInstances_NonBubbleExcluded(t *testing.T) {
	withRunListAllOverride(t, func() ([]byte, error) {
		return []byte(`{"name":"docker","status":"Running","cpus":2,"memory":1073741824,"disk":1073741824}
{"name":"default","status":"Running","cpus":2,"memory":1073741824,"disk":1073741824}
`), nil
	})

	fleet, err := ListBubbleInstances()
	require.NoError(t, err)
	require.Empty(t, fleet, "non-bubble Lima instances must never appear in the fleet")
}

func TestListBubbleInstances_NDJSONMultiLine(t *testing.T) {
	withRunListAllOverride(t, func() ([]byte, error) {
		return []byte(`{"name":"bubble-zeta-111","status":"Running","cpus":2,"memory":1073741824,"disk":1073741824}
{"name":"bubble-alpha-222","status":"Stopped","cpus":0,"memory":0,"disk":0,"config":{"cpus":2,"memory":"2GiB","disk":"5GiB"}}
{"name":"bubble-shared","status":"Running","cpus":4,"memory":1073741824,"disk":1073741824}
`), nil
	})

	fleet, err := ListBubbleInstances()
	require.NoError(t, err)
	require.Len(t, fleet, 3, "every NDJSON line must be decoded, not just the first")
	require.Equal(t, "bubble-shared", fleet[0].Name, "bubble-shared is pinned first")
	require.Equal(t, "bubble-alpha-222", fleet[1].Name, "remaining VMs are alphabetical")
	require.Equal(t, "bubble-zeta-111", fleet[2].Name)
}
