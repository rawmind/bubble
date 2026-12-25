package export

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTheSymlinkNoteNamesLinksThatMayLeaveTheRepoFirst(t *testing.T) {
	var links []symlinkChange
	for i := range maxNamedPaths {
		links = append(links, symlinkChange{fmt.Sprintf("a%02d", i), "b..c"})
	}
	links = append(links, symlinkChange{"zy", "x/../../y"}, symlinkChange{"zz", "/Users/x/.ssh"})
	note := joinCapped(outsideLinksFirst(links))
	require.True(t, strings.HasPrefix(note, `"zy" -> "x/../../y", "zz" -> "/Users/x/.ssh", "a00" -> `), note)
	require.Contains(t, note, "and 2 more")
}
