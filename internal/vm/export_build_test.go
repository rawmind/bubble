package vm

import (
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/hostexport"
)

func TestOnlyCopiedIgnoredGitignoresAboveACandidateAreRead(t *testing.T) {
	saved := map[string]hostexport.Entry{}
	listed := map[string]hostexport.Entry{}
	for _, name := range []string{".gitignore", "venv/.gitignore", "venv/lib/.gitignore", "other/.gitignore", "src/.gitignore"} {
		e := hostexport.Entry{Kind: 'f', Name: name}
		saved[name], listed[name] = e, e
	}
	listed["venv/lib/new/.gitignore"] = hostexport.Entry{Kind: 'f', Name: "venv/lib/new/.gitignore"}
	t0 := map[string]hostexport.TreeEntry{"src/.gitignore": {Mode: hostexport.ModeFile}}
	plan := hostexport.Plan{
		Listed:         listed,
		New:            []hostexport.Entry{{Kind: 'f', Name: "venv/lib/new/x.py"}, {Kind: 'f', Name: "src/new.go"}},
		IgnoredChanged: []hostexport.Entry{{Kind: 'f', Name: "venv/lib/old.py"}},
	}
	var names []string
	for _, e := range copiedGitignoresAbove(plan, t0, saved) {
		names = append(names, e.Name)
	}
	require.Equal(t, []string{".gitignore", "venv/.gitignore", "venv/lib/.gitignore"}, names)
	require.Empty(t, copiedGitignoresAbove(plan, t0, nil))
}

func TestTheNewListingKeepsCopiedFilesTheHostIgnores(t *testing.T) {
	listing := []listEntry{{kind: 'f', name: "a"}, {kind: 'f', name: ".env"}, {kind: 'f', name: "agent.log"}}
	t1 := map[string]hostexport.TreeEntry{"a": {Mode: hostexport.ModeFile}}
	kept := keptListing(listing, t1, nil, nil, map[string]bool{".env": true})
	require.Equal(t, listing[:2], kept)
}
