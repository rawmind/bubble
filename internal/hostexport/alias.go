package hostexport

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

var folder = cases.Fold()

func aliasKey(name string) string {
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = norm.NFD.String(strings.Map(smallestCase, folder.String(norm.NFD.String(p))))
	}
	return strings.Join(parts, "/")
}

func smallestCase(r rune) rune {
	least := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		least = min(least, next)
	}
	return least
}

const BubbleIgnoreFile = ".bubbleignore"

func IsBubbleIgnore(name string) bool {
	return aliasKey(name) == aliasKey(BubbleIgnoreFile)
}

type AliasError struct {
	A, B string
}

func (e *AliasError) Error() string {
	return fmt.Sprintf("bubble: error: the sandbox has two names that are the same file on the Mac: %s and %s. Nothing was written. Rename or remove one of them in the sandbox, then export again", strconv.Quote(e.A), strconv.Quote(e.B))
}

func CheckAliases(t1 map[string]TreeEntry, t0 map[string]TreeEntry, added, deleted []string) error {
	t0Dirs := ParentDirs(keysOf(t0))
	addedSet := map[string]bool{}
	for _, a := range added {
		addedSet[a] = true
	}
	all := map[string]bool{}
	for name := range t1 {
		all[name] = addedSet[name]
	}
	for dir := range ParentDirs(keysOf(t1)) {
		_, old := t0Dirs[dir]
		all[dir] = !old
	}
	byKey := map[string][]string{}
	for name := range all {
		k := aliasKey(name)
		byKey[k] = append(byKey[k], name)
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		names := byKey[k]
		if len(names) < 2 {
			continue
		}
		sort.Strings(names)
		for _, n := range names {
			if all[n] {
				other := names[0]
				if other == n {
					other = names[1]
				}
				return &AliasError{A: other, B: n}
			}
		}
	}
	t1Dirs := ParentDirs(keysOf(t1))
	gone := append([]string{}, deleted...)
	for dir := range ParentDirs(func(yield func(string) bool) {
		for _, d := range deleted {
			if !yield(d) {
				return
			}
		}
	}) {
		if _, kept := t1Dirs[dir]; !kept {
			gone = append(gone, dir)
		}
	}
	deletedKeys := map[string]string{}
	for _, d := range gone {
		deletedKeys[aliasKey(d)] = d
	}
	var fresh []string
	for name, isNew := range all {
		if isNew {
			fresh = append(fresh, name)
		}
	}
	sort.Strings(fresh)
	for _, a := range fresh {
		if d, ok := deletedKeys[aliasKey(a)]; ok && d != a {
			return &AliasError{A: d, B: a}
		}
	}
	return nil
}
