package vm

import (
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func TestBaseImageTagFor(t *testing.T) {
	cfg := config.Config{MainRepo: "proj", Name: "bubble-proj-1111111111111111", ContainerdUser: "wanderer"}

	t.Run("per-project", func(t *testing.T) {
		vmName := cfg.Name
		require.False(t, cfg.IsShared(vmName))
		require.Equal(t, "bubble-agent", imageTagFor(vmName, cfg))
		require.Equal(t, imageTagFor(vmName, cfg)+"-base", baseImageTagFor(vmName, cfg))
	})

	t.Run("shared", func(t *testing.T) {
		vmName := SharedVMName
		require.True(t, cfg.IsShared(vmName))
		require.Equal(t, cfg.Name, imageTagFor(vmName, cfg))
		require.Equal(t, imageTagFor(vmName, cfg)+"-base", baseImageTagFor(vmName, cfg))
	})

	t.Run("two projects in the shared VM get distinct base tags", func(t *testing.T) {
		other := config.Config{MainRepo: "proj", Name: "bubble-other-2222222222222222", ContainerdUser: "wanderer"}
		require.NotEqual(t, baseImageTagFor(SharedVMName, cfg), baseImageTagFor(SharedVMName, other))
	})

	t.Run("the base tag never collides with the final tag", func(t *testing.T) {
		require.NotEqual(t, imageTagFor(cfg.Name, cfg), baseImageTagFor(cfg.Name, cfg))
		require.NotEqual(t, imageTagFor(SharedVMName, cfg), baseImageTagFor(SharedVMName, cfg))
	})
}
