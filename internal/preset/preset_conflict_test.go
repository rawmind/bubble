package preset

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Resolve dedupes by preset identity, which says nothing about the paths
// those presets ask for. Every outcome of a path collision is silent (a mode
// silently lost) or opaque (an aborted launch reported as "Failed to prepare
// sandbox credential paths"), so it has to fail at selection time.
func TestCheckMountPathConflicts(t *testing.T) {
	mk := func(ref string, mounts ...Mount) Preset {
		return New(ref, mounts, nil, "echo hi", "", ref, nil)
	}

	t.Run("two presets claiming one path", func(t *testing.T) {
		err := CheckMountPathConflicts([]Preset{
			mk("alpha", Mount{Path: ".claude", Kind: "dir", Mode: "0700"}),
			mk("beta", Mount{Path: ".claude", Kind: "dir", Mode: "0755"}),
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "alpha")
		require.Contains(t, err.Error(), "beta")
		require.Contains(t, err.Error(), ".claude")
	})

	t.Run("dir in one preset and file in another", func(t *testing.T) {
		err := CheckMountPathConflicts([]Preset{
			mk("alpha", Mount{Path: ".claude", Kind: "dir", Mode: "0700"}),
			mk("beta", Mount{Path: ".claude", Kind: "file", Mode: "0600"}),
		})
		require.Error(t, err, "mkdir then `printf > <dir>` aborts the launch under set -e")
	})

	t.Run("one preset claiming a path twice", func(t *testing.T) {
		err := CheckMountPathConflicts([]Preset{
			mk("alpha",
				Mount{Path: ".claude", Kind: "dir", Mode: "0700"},
				Mount{Path: ".claude", Kind: "dir", Mode: "0755"}),
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "twice")
	})

	t.Run("distinct paths and nesting are fine", func(t *testing.T) {
		require.NoError(t, CheckMountPathConflicts([]Preset{
			mk("alpha", Mount{Path: ".claude", Kind: "dir", Mode: "0700"}),
			mk("beta",
				Mount{Path: ".claude.json", Kind: "file", Mode: "0600"},
				Mount{Path: ".config/cursor", Kind: "dir", Mode: "0700"}),
		}))
	})

	t.Run("the built-ins do not collide", func(t *testing.T) {
		var builtins []Preset
		for _, name := range BuiltinNames() {
			p, err := LoadBuiltin(name)
			require.NoError(t, err)
			builtins = append(builtins, p)
		}
		require.NoError(t, CheckMountPathConflicts(builtins),
			"selecting every built-in at once must stay a supported thing to do")
	})
}

// The check belongs to Resolve so it fails host-side, before ensureVM: a
// selection error should not cost a user a VM boot to discover.
func TestResolve_RejectsCollidingMountPaths(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
		return p
	}

	a := write("a.yaml", "name: aaa\nmounts:\n  - path: .shared\n    kind: dir\n    mode: \"0700\"\n")
	b := write("b.yaml", "name: bbb\nmounts:\n  - path: .shared\n    kind: dir\n    mode: \"0755\"\n")
	c := write("c.yaml", "name: ccc\nmounts:\n  - path: .own\n    kind: dir\n    mode: \"0700\"\n")

	_, err := Resolve(dir, []string{a, b})
	require.Error(t, err)
	require.Contains(t, err.Error(), ".shared")
	// SourceRef, not name: for a file preset the resolved path is what tells the
	// user which of their own files to edit.
	require.Contains(t, err.Error(), a)
	require.Contains(t, err.Error(), b)

	got, err := Resolve(dir, []string{a, c})
	require.NoError(t, err, "distinct paths must still resolve")
	require.Len(t, got, 2)
}
