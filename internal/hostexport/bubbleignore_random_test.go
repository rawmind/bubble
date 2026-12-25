package hostexport

import (
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const randomRuleSets = 300

var (
	randomFolders = []string{"", "a", "a/b", "a/b/a", "build", "build/a", "d d", "é", "é/a", "[a]", "日本"}
	randomNames   = []string{"b", "ab", "abc", "a.b", "x.log", "keep.log", "gen", "a b", "é", "éa", "日", "[", "]", "a]", "-", "!a", "*", "?", `a\b`, "^", "1"}
	randomPieces  = []string{"a", "b", "ab", ".log", "build", "gen", "é", "日", "*", "*", "**", "?", "/", "/", "[ab]", "[!a]", "[^b]", "[a-c]", "[é]", "[!é]", "[[:alpha:]]", "[[:digit:]]", "[b-a1]", "[[:none:]]", "[a/b]", "***", "- ", "+ ", "**/", "/**", `\*`, `\a`, `\é`, "[", "]", "-", " "}
)

func randomTree(t *testing.T) (string, []string) {
	t.Helper()
	root := t.TempDir()
	var paths []string
	for _, folder := range randomFolders {
		for _, name := range randomNames {
			p := filepath.Join(folder, name)
			if slices.Contains(randomFolders, p) {
				continue
			}
			full := filepath.Join(root, p)
			require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
			require.NoError(t, os.WriteFile(full, nil, 0o644))
			paths = append(paths, p)
		}
	}
	return root, paths
}

func randomRule(r *rand.Rand, paths []string) string {
	var rule string
	if r.Intn(2) == 0 {
		parts := strings.Split(paths[r.Intn(len(paths))], "/")
		chars := []rune(strings.Join(parts[r.Intn(len(parts)):], "/"))
		for _, c := range chars {
			switch r.Intn(10) {
			case 0:
				rule += "?"
			case 1:
				rule += "*"
			case 2:
				rule += "[" + string(c) + "]"
			default:
				rule += string(c)
			}
		}
	} else {
		for range 1 + r.Intn(5) {
			rule += randomPieces[r.Intn(len(randomPieces))]
		}
	}
	switch r.Intn(8) {
	case 0:
		rule = "/" + rule
	case 1:
		rule += "/"
	case 2:
		rule = "**/" + rule
	case 3:
		rule += "/**"
	case 4:
		rule += "/***"
	}
	if r.Intn(5) == 0 {
		rule = "!" + rule
	}
	return strings.TrimSpace(rule)
}

func rsyncHides(t *testing.T, root string, rules, paths []string) map[string]bool {
	t.Helper()
	var includes, excludes []string
	for _, rule := range rules {
		if rest, ok := strings.CutPrefix(rule, "!"); ok {
			includes = append(includes, "--include", rest)
		} else {
			excludes = append(excludes, "--exclude", rule)
		}
	}
	dest := t.TempDir()
	args := append(append([]string{"-a"}, includes...), excludes...)
	cmd := exec.Command("/usr/bin/rsync", append(args, root+"/", dest+"/")...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%q: %s", rules, out)
	hidden := map[string]bool{}
	for _, p := range paths {
		if _, err := os.Lstat(filepath.Join(dest, p)); err != nil {
			hidden[p] = true
		}
	}
	return hidden
}

func TestRuleSetAgreesWithTheHostRsyncOnRandomRules(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("bubble follows the rsync that comes with macOS")
	}
	root, paths := randomTree(t)
	for seed := range int64(randomRuleSets) {
		r := rand.New(rand.NewSource(seed))
		var rules []string
		for range 1 + r.Intn(3) {
			if rule := randomRule(r, paths); strings.Trim(rule, "!") != "" && !strings.HasPrefix(rule, "#") {
				rules = append(rules, rule)
			}
		}
		want := rsyncHides(t, root, rules, paths)
		rs := NewRuleSet(rules)
		var tooLittle, tooMuch []string
		for _, p := range paths {
			switch hides := rs.Hides(p); {
			case want[p] && !hides:
				tooLittle = append(tooLittle, p)
			case !want[p] && hides:
				tooMuch = append(tooMuch, p)
			}
		}
		if len(tooLittle)+len(tooMuch) > 0 {
			t.Errorf("seed %d, rules %q: rsync hides %q and bubble does not; bubble hides %q and rsync does not", seed, rules, tooLittle, tooMuch)
		}
	}
}
