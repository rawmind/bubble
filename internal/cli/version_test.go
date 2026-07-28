package cli

import (
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/version"
)

func TestRootCmd_VersionFlagPrintsBubblePrefixedVersion(t *testing.T) {
	out, err := execRoot(t, []string{"--version"})
	require.NoError(t, err)

	require.Contains(t, out, "bubble")
	require.Contains(t, out, version.Version())
	require.NotEmpty(t, version.Version())
}
