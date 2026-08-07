package vm

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

// D-20: the VM-side credential path is project-scoped in the shared VM and
// byte-identical to the pre-namespacing form per-project, so nothing migrates.
func TestPresetVMPathFor(t *testing.T) {
	cfg := config.Config{Name: "bubble-proj-1111111111111111", ContainerdUser: "wanderer"}

	t.Run("per-project is unchanged from the pre-namespacing form", func(t *testing.T) {
		require.False(t, sharedMode(cfg.Name, cfg))
		require.Equal(t, "/home/wanderer/.claude", presetVMPathFor(cfg.Name, cfg, ".claude"))
		require.Equal(t, "/home/wanderer/.config/cursor", presetVMPathFor(cfg.Name, cfg, ".config/cursor"))
	})

	t.Run("shared is namespaced by project", func(t *testing.T) {
		require.True(t, sharedMode(SharedVMName, cfg))
		require.Equal(t,
			"/home/wanderer/credentials/bubble-proj-1111111111111111/.claude",
			presetVMPathFor(SharedVMName, cfg, ".claude"))
	})

	t.Run("two projects in the shared VM get distinct paths", func(t *testing.T) {
		other := config.Config{Name: "bubble-other-2222222222222222", ContainerdUser: "wanderer"}
		a := presetVMPathFor(SharedVMName, cfg, ".claude")
		b := presetVMPathFor(SharedVMName, other, ".claude")
		require.NotEqual(t, a, b)
		require.False(t, strings.HasPrefix(a, b), "neither project's path may contain the other's")
		require.False(t, strings.HasPrefix(b, a))
	})

	t.Run("the run user is honoured", func(t *testing.T) {
		other := config.Config{Name: cfg.Name, ContainerdUser: "someone"}
		require.Equal(t, "/home/someone/.claude", presetVMPathFor(other.Name, other, ".claude"))
	})
}

// baseImageTagFor is a deterministic sibling of imageTagFor (D-17). This pins
// the sibling relationship itself rather than the two literal strings, so a
// future change to imageTagFor cannot silently desynchronize the two names.
func TestBaseImageTagFor(t *testing.T) {
	cfg := config.Config{Name: "bubble-proj-1111111111111111", ContainerdUser: "wanderer"}

	t.Run("per-project", func(t *testing.T) {
		vmName := cfg.Name
		require.False(t, sharedMode(vmName, cfg))
		require.Equal(t, "bubble-agent", imageTagFor(vmName, cfg))
		require.Equal(t, imageTagFor(vmName, cfg)+"-base", baseImageTagFor(vmName, cfg))
	})

	t.Run("shared", func(t *testing.T) {
		vmName := SharedVMName
		require.True(t, sharedMode(vmName, cfg))
		require.Equal(t, cfg.Name, imageTagFor(vmName, cfg))
		require.Equal(t, imageTagFor(vmName, cfg)+"-base", baseImageTagFor(vmName, cfg))
	})

	t.Run("two projects in the shared VM get distinct base tags", func(t *testing.T) {
		other := config.Config{Name: "bubble-other-2222222222222222", ContainerdUser: "wanderer"}
		require.NotEqual(t, baseImageTagFor(SharedVMName, cfg), baseImageTagFor(SharedVMName, other))
	})

	t.Run("the base tag never collides with the final tag", func(t *testing.T) {
		require.NotEqual(t, imageTagFor(cfg.Name, cfg), baseImageTagFor(cfg.Name, cfg))
		require.NotEqual(t, imageTagFor(SharedVMName, cfg), baseImageTagFor(SharedVMName, cfg))
	})
}
