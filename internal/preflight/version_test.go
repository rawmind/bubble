package preflight

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseLimaVersion_TypicalOutput(t *testing.T) {
	ver, err := parseLimaVersion("limactl version 2.1.4\n")
	require.NoError(t, err)
	require.Equal(t, limaVersion{2, 1, 4}, ver)
}

func TestParseLimaVersion_ExactMinimumBoundary(t *testing.T) {
	ver, err := parseLimaVersion("limactl version 0.21.0")
	require.NoError(t, err)
	require.Equal(t, limaVersion{0, 21, 0}, ver)
}

func TestParseLimaVersion_EmptyOrUnparseableNeverPanics(t *testing.T) {
	tests := []string{"", "no version here"}

	for _, in := range tests {
		t.Run(in, func(t *testing.T) {
			require.NotPanics(t, func() {
				_, err := parseLimaVersion(in)
				require.Error(t, err)
			})
		})
	}
}

func TestParseLimaVersion_OverflowingComponentReturnsError(t *testing.T) {
	// 25-digit number overflows Go's int — must return an error, not a
	// silently truncated/wrapped value.
	_, err := parseLimaVersion("limactl version 9999999999999999999999999.0.0")
	require.Error(t, err)
}

func TestLimaVersion_LessThan_EqualIsFalse(t *testing.T) {
	require.False(t, limaVersion{0, 21, 0}.LessThan(minLimaVersion), "equal versions must pass the >= gate")
}

func TestLimaVersion_LessThan_BelowAndAboveMinimum(t *testing.T) {
	require.True(t, limaVersion{0, 20, 9}.LessThan(minLimaVersion))
	require.False(t, limaVersion{0, 21, 1}.LessThan(minLimaVersion))
}

func TestLimaVersion_LessThan_NumericNotLexicographicComparison(t *testing.T) {
	// Lexicographic string comparison would get both of these backwards:
	// "9" > "21" and "100" < "21" as strings.
	require.True(t, limaVersion{0, 9, 0}.LessThan(limaVersion{0, 21, 0}))
	require.False(t, limaVersion{0, 100, 0}.LessThan(limaVersion{0, 21, 0}))
}

func TestLimaVersion_String(t *testing.T) {
	require.Equal(t, "0.21.0", minLimaVersion.String())
}

func TestParseLimaVersion_ErrorMessageContainsInput(t *testing.T) {
	_, err := parseLimaVersion("no version here")
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "no version here"))
}
