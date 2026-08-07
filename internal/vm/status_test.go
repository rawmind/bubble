package vm

import (
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func TestInspectInstance_RunningReadsTopLevelSizing(t *testing.T) {
	withRunListOverride(t, func(string) ([]byte, error) {
		return []byte(`{"name":"bubble-shared","status":"Running","cpus":12,"memory":34788605952,"disk":64424509440,"config":{"cpus":4,"memory":"9999MiB","disk":"10GiB"}}`), nil
	})

	inst, err := InspectInstance("bubble-shared")
	require.NoError(t, err)
	require.Equal(t, "running", inst.State)
	require.Equal(t, "12", inst.CPUs)
	require.Equal(t, "32.4 GiB", inst.Memory)
	require.Equal(t, "60.0 GiB", inst.Disk)
}

func TestInspectInstance_StoppedReadsNestedConfigSizing(t *testing.T) {
	withRunListOverride(t, func(string) ([]byte, error) {
		return []byte(`{"name":"bubble-shared","status":"Stopped","cpus":0,"memory":0,"disk":0,"config":{"cpus":12,"memory":"33177MiB","disk":"60GiB"}}`), nil
	})

	inst, err := InspectInstance("bubble-shared")
	require.NoError(t, err)
	require.Equal(t, "stopped", inst.State)
	require.Equal(t, "12", inst.CPUs)
	require.Equal(t, "33177MiB", inst.Memory)
	require.Equal(t, "60GiB", inst.Disk)
}

func TestInspectInstance_NonexistentNeverErrors(t *testing.T) {
	withRunListOverride(t, func(string) ([]byte, error) {
		_, err := exec.Command("sh", "-c", `echo 'level=fatal msg="unmatched instances"' 1>&2; exit 1`).Output()
		return nil, err
	})

	inst, err := InspectInstance("bubble-missing-abc123")
	require.NoError(t, err)
	require.Equal(t, "nonexistent", inst.State)
}

func TestInspectInstance_OtherSubprocessFailureErrors(t *testing.T) {
	withRunListOverride(t, func(string) ([]byte, error) {
		_, err := exec.Command("sh", "-c", "echo permission denied 1>&2; exit 1").Output()
		return nil, err
	})

	_, err := InspectInstance("bubble-x-abc")
	require.Error(t, err)
}

func TestImageMarkerIsCurrent_MissingMarkerIsNotCurrentNoError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	cfg, err := config.New("bubble-x-abc")
	require.NoError(t, err)

	current, err := ImageMarkerIsCurrent("bubble-x-abc", cfg)
	require.NoError(t, err)
	require.False(t, current)
}
