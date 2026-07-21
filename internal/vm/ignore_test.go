package vm

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadBubbleIgnore_ParsesIncludesAndExcludes(t *testing.T) {
    dir := t.TempDir()
    content := "!.planning/PROJECT.md\n.planning/*\nbin/\n"
    err := os.WriteFile(filepath.Join(dir, BubbleIgnoreFileName), []byte(content), 0o644)
    require.NoError(t, err)

    im, err := readBubbleIgnore(dir)
    require.NoError(t, err)
    require.Equal(t, []string{".planning/PROJECT.md"}, im.includes)
    require.Equal(t, []string{".planning/*", "bin/"}, im.excludes)
}

func TestBuildRsyncArgs_IncludeRulesComeBeforeExcludeRules(t *testing.T) {
    im := IgnoreMatcher{
        includes: []string{".planning/", ".planning/PROJECT.md"},
        excludes: []string{".planning/*", "bin/"},
    }

    args := buildRsyncArgs(im, "/src/", "/dst/")

    require.Equal(t, []string{
        "rsync", "-a", "--delete", "--delete-excluded",
        "--include", ".planning/",
        "--include", ".planning/PROJECT.md",
        "--exclude", ".planning/*",
        "--exclude", "bin/",
        "/src/", "/dst/",
    }, args)
}