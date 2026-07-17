package naming

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var nameFormatRe = regexp.MustCompile(`^bubble-[a-z0-9-]+-[0-9a-f]{16}$`)

func TestName_Deterministic(t *testing.T) {
	dir := "/Users/a/project"

	first, err := Name(dir)
	require.NoError(t, err)

	second, err := Name(dir)
	require.NoError(t, err)

	require.Equal(t, first, second, "Name must return the identical string for repeated calls with the same path")
}

func TestName_CollisionSafeAcrossSharedBasenames(t *testing.T) {
	nameA, err := Name("/Users/a/project")
	require.NoError(t, err)

	nameB, err := Name("/Users/b/project")
	require.NoError(t, err)

	require.NotEqual(t, nameA, nameB, "two different absolute paths sharing a basename must produce different names")
}

func TestName_OutputFormat(t *testing.T) {
	t.Run("simple path", func(t *testing.T) {
		name, err := Name("/Users/a/project")
		require.NoError(t, err)
		require.Regexp(t, nameFormatRe, name)

		// Assert the digest segment is truncated to 16 hex chars per D-01.
		parts := strings.Split(name, "-")
		digest := parts[len(parts)-1]
		require.Len(t, digest, 16, "digest must be truncated to 16 hex characters per D-01")
	})

	t.Run("adversarial basename still matches strict slug charset", func(t *testing.T) {
		name, err := Name("/tmp/My Project!")
		require.NoError(t, err)
		require.Regexp(t, nameFormatRe, name)
	})
}

func TestName_SlugifiesUppercaseSpacesAndPunctuation(t *testing.T) {
	name, err := Name("/tmp/My Project!")
	require.NoError(t, err)

	require.Regexp(t, nameFormatRe, name)

	// slug is everything between the leading "bubble-" and the trailing
	// "-<16 hex chars>".
	trimmed := strings.TrimPrefix(name, "bubble-")
	trimmed = trimmed[:len(trimmed)-len("-")-16]
	require.Regexp(t, `^[a-z0-9-]+$`, trimmed)
	require.False(t, strings.HasPrefix(trimmed, "-"), "slug must not have a leading hyphen")
	require.False(t, strings.HasSuffix(trimmed, "-"), "slug must not have a trailing hyphen")
}

func TestName_EmptySlugFallsBackToProject(t *testing.T) {
	tests := []struct {
		name string
		dir  string
	}{
		{name: "root directory", dir: "/"},
		{name: "punctuation-only basename", dir: "/tmp/!!!"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, err := Name(tt.dir)
			require.NoError(t, err)
			require.Regexp(t, nameFormatRe, name)
			require.NotContains(t, name, "bubble--", "empty slug must fall back to \"project\", never produce a double hyphen")
			require.True(t, strings.HasPrefix(name, "bubble-project-"), "expected fallback slug \"project\", got name %q", name)
		})
	}
}

func TestName_RelativePathResolvesToSameAsAbsolute(t *testing.T) {
	tmpDir := t.TempDir()

	origWd, err := os.Getwd()
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, os.Chdir(origWd))
	})

	require.NoError(t, os.Chdir(tmpDir))

	viaRelative, err := Name(".")
	require.NoError(t, err)

	// os.Getwd (used internally by filepath.Abs for relative inputs) returns
	// the OS-resolved working directory, which may differ from tmpDir's raw
	// string on platforms where the temp dir sits behind a symlink (e.g.
	// macOS /tmp -> /private/tmp). Resolve via os.Getwd directly so the
	// comparison is apples-to-apples with what Name(".") actually hashes.
	resolvedWd, err := os.Getwd()
	require.NoError(t, err)

	viaAbsolute, err := Name(resolvedWd)
	require.NoError(t, err)

	require.Equal(t, viaAbsolute, viaRelative)
}

func TestName_AdversarialBasenamesContainNoShellMetacharacters(t *testing.T) {
	adversarial := []string{
		"; rm -rf /",
		"$(whoami)",
		"`whoami`",
		"a|b",
		"a && b",
	}

	disallowed := []string{";", "$", "(", ")", "`", "|", "&"}

	for _, base := range adversarial {
		t.Run(base, func(t *testing.T) {
			name, err := Name(filepath.Join("/tmp", base))
			require.NoError(t, err)
			require.Regexp(t, nameFormatRe, name)

			for _, ch := range disallowed {
				require.NotContains(t, name, ch, "name must never contain shell metacharacter %q", ch)
			}
		})
	}
}

func TestName_SlugIsCappedAtTwentyCharacters(t *testing.T) {
	name, err := Name("/tmp/a-very-long-project-directory-name-indeed")
	require.NoError(t, err)
	require.Regexp(t, nameFormatRe, name)

	trimmed := strings.TrimPrefix(name, "bubble-")
	trimmed = trimmed[:len(trimmed)-len("-")-16]

	require.LessOrEqual(t, len(trimmed), 20, "slug must be capped at 20 characters per D-02")
	require.False(t, strings.HasSuffix(trimmed, "-"), "slug must not have a trailing hyphen after truncation")
}

func TestName_EmptyDirResolvesToCWD(t *testing.T) {
	name, err := Name("")
	require.NoError(t, err)
	require.Regexp(t, nameFormatRe, name)
}

func TestName_NonASCIIBasenameProducesSaneSlug(t *testing.T) {
	nameA, err := Name("/tmp/café-app-🚀")
	require.NoError(t, err)
	require.Regexp(t, nameFormatRe, nameA)

	nameB, err := Name("/tmp/résumé-tool-✨")
	require.NoError(t, err)
	require.Regexp(t, nameFormatRe, nameB)

	require.NotEqual(t, nameA, nameB, "two distinct non-ASCII paths must produce distinct digests")
}
