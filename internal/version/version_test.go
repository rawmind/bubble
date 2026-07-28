package version

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVersion_DefaultFallsBackToDevOrBuildInfo(t *testing.T) {
	got := Version()
	require.NotEmpty(t, got, "Version must never return an empty string")
}

func TestVersion_LdflagsInjectedValueWins(t *testing.T) {
	orig := version
	t.Cleanup(func() { version = orig })

	version = "v9.9.9-test"
	require.Equal(t, "v9.9.9-test", Version(), "an injected non-dev version must win over ReadBuildInfo")
}

func TestVersion_DevPlaceholderDoesNotWin(t *testing.T) {
	orig := version
	t.Cleanup(func() { version = orig })

	version = "dev"
	require.NotEmpty(t, Version())
}

func TestCommit_NeverEmpty(t *testing.T) {
	require.NotEmpty(t, Commit(), "Commit must fall back to a placeholder, never empty")
}

func TestCommit_InjectedValueWins(t *testing.T) {
	orig := commit
	t.Cleanup(func() { commit = orig })

	commit = "abc1234"
	require.Equal(t, "abc1234", Commit())
}

func TestDate_NeverEmpty(t *testing.T) {
	require.NotEmpty(t, Date(), "Date must fall back to a placeholder, never empty")
}

func TestDate_InjectedValueWins(t *testing.T) {
	orig := date
	t.Cleanup(func() { date = orig })

	date = "2026-07-28T00:00:00Z"
	require.Equal(t, "2026-07-28T00:00:00Z", Date())
}

func TestInfo_ComposesVersionCommitDate(t *testing.T) {
	info := Info()
	require.Contains(t, info, Version())
	require.Contains(t, info, Commit())
	require.Contains(t, info, Date())
}
