package vm

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
)

func TestImageTagForDefaultReturnsBubbleAgent(t *testing.T) {
	cfg := config.Config{Name: "bubble-proj-abc"}
	require.Equal(t, "bubble-agent", imageTagFor(cfg.Name, cfg))
}

func TestImageTagForSharedReturnsProjectName(t *testing.T) {
	cfg := config.Config{Name: "bubble-proj-abc"}
	require.Equal(t, "bubble-proj-abc", imageTagFor("bubble-shared", cfg))
}

func TestWorkspaceRelPathForDefaultAndShared(t *testing.T) {
	cfg := config.Config{Name: "bubble-proj-abc"}
	require.Equal(t, config.VMWorkspaceDir, workspaceRelPathFor(cfg.Name, cfg))
	require.Equal(t, config.VMWorkspaceDir+"/bubble-proj-abc", workspaceRelPathFor("bubble-shared", cfg))
}

func TestSameBasenameDistinctAbsPathDistinctKey(t *testing.T) {
	root := t.TempDir()
	pathA := filepath.Join(root, "one", "project")
	pathB := filepath.Join(root, "two", "project")

	nameA, err := naming.NameWithPostfix(pathA)
	require.NoError(t, err)
	nameB, err := naming.NameWithPostfix(pathB)
	require.NoError(t, err)
	require.NotEqual(t, nameA, nameB, "identical basenames at distinct abspaths must key to distinct names")

	cfgA := config.Config{Name: nameA}
	cfgB := config.Config{Name: nameB}

	require.NotEqual(t, imageTagFor("bubble-shared", cfgA), imageTagFor("bubble-shared", cfgB))
	require.NotEqual(t, workspaceRelPathFor("bubble-shared", cfgA), workspaceRelPathFor("bubble-shared", cfgB))
}

func TestDefaultModeVmNameEqualsCfgName(t *testing.T) {
	cfg := config.Config{Name: "bubble-proj-abc"}
	require.False(t, sharedMode(cfg.Name, cfg))
	require.True(t, sharedMode("bubble-shared", cfg))
}
