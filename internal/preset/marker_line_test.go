package preset

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// renderMarker writes four "\n"-joined lines that markerLine reads back
// POSITIONALLY. Resolve guarded that round trip against "," (D-31) but not
// against "\n" — and a macOS filename may legitimately contain one, which wrote
// a five-line marker and left hydrateFromMarker reading the path's tail as the
// Dockerfile path.
func TestResolve_RejectsALineBreakInAPresetPath(t *testing.T) {
	dir := t.TempDir()

	for _, tc := range []struct {
		name string
		base string
	}{
		{"newline", "my\npreset.yaml"},
		{"carriage return", "my\rpreset.yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.base)
			require.NoError(t, os.WriteFile(p,
				[]byte("name: liney\nmounts:\n  - path: .liney\n    kind: dir\n    mode: \"0700\"\n"), 0o644))

			// Both spellings the user can reach: the cwd-relative form, which
			// only becomes a marker-breaking value once joined with cwd, and the
			// already-absolute form.
			for _, arg := range []string{"./" + tc.base, p} {
				_, err := Resolve(dir, []string{arg})
				require.Error(t, err, "%q must be refused before it can reach the marker", arg)
				require.Contains(t, err.Error(), "image-built marker")
			}
		})
	}

	// A comma is still refused with its own D-31 wording.
	_, err := Resolve(dir, []string{"./a,b.yaml"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "comma")
}

func TestMarkerLineBreaker(t *testing.T) {
	require.Equal(t, "", MarkerLineBreaker("/abs/path/my-agent.yaml"))
	require.Equal(t, "", MarkerLineBreaker("claude-code"))
	require.Equal(t, "", MarkerLineBreaker(""))
	require.Equal(t, "a newline", MarkerLineBreaker("a\nb"))
	require.Equal(t, "a carriage return", MarkerLineBreaker("a\rb"))
	require.True(t, strings.HasPrefix(MarkerLineBreaker("a\r\nb"), "a "))
}
