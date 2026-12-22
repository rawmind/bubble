package vm

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/preset"
)

func mountSetTestConfig(t *testing.T, presets ...preset.Preset) config.Config {
	t.Helper()
	cfg := config.Config{MainRepo: "proj", Name: "bubble-x", SandboxDir: t.TempDir(), ContainerdUser: "wanderer", Presets: presets}
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))
	return cfg
}

func namedMountSetTestConfig(t *testing.T, name string, presets ...preset.Preset) config.Config {
	t.Helper()
	cfg := config.Config{MainRepo: "proj", Name: name, SandboxDir: t.TempDir(), ContainerdUser: "wanderer", Presets: presets}
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))
	return cfg
}

func namespacingTestPreset() preset.Preset {
	return preset.New("claude-ish", []preset.Mount{
		{Path: ".claude", Kind: "dir", Mode: "0700"},
		{Path: ".config/cursor", Kind: "dir", Mode: "0700"},
		{Path: ".claude.json", Kind: "file", Mode: "0600", Init: "{}"},
	}, nil, "echo claude", "", "claude-ish", []byte("name: claude-ish\n"))
}

func vmPathsOf(ms MountSet) []string {
	var out []string
	for _, d := range ms.Directories {
		out = append(out, d.VMPath)
	}
	for _, f := range ms.Files {
		out = append(out, f.VMPath)
	}
	return out
}

func containerPathsOf(ms MountSet) []string {
	var out []string
	for _, d := range ms.Directories {
		out = append(out, d.ContainerEntry.Path)
	}
	for _, f := range ms.Files {
		out = append(out, f.ContainerEntry.Path)
	}
	return out
}

func TestMountSet_SharedNamespacing(t *testing.T) {
	a := namedMountSetTestConfig(t, "bubble-alpha-1111111111111111", namespacingTestPreset())
	b := namedMountSetTestConfig(t, "bubble-beta-2222222222222222", namespacingTestPreset())

	msA, err := MountSetFor(SharedVMName, a)
	require.NoError(t, err)
	msB, err := MountSetFor(SharedVMName, b)
	require.NoError(t, err)

	vmA, vmB := vmPathsOf(msA), vmPathsOf(msB)
	require.Len(t, vmA, 3)
	require.Len(t, vmB, 3)

	require.Equal(t, containerPathsOf(msA), containerPathsOf(msB),
		"container paths must be identical — the agent finds its config where it always was")
	require.Equal(t,
		[]string{"/home/wanderer/.claude", "/home/wanderer/.config/cursor", "/home/wanderer/.claude.json"},
		containerPathsOf(msA))

	for i := range vmA {
		require.NotEqual(t, vmA[i], vmB[i], "every VM path must differ between the two projects")
	}
	for _, pa := range vmA {
		for _, pb := range vmB {
			require.False(t, strings.HasPrefix(pa, pb+"/"), "%q must not live inside %q", pa, pb)
			require.False(t, strings.HasPrefix(pb, pa+"/"), "%q must not live inside %q", pb, pa)
		}
	}
}

func TestMountSet_PerProjectPathsUnchanged(t *testing.T) {
	cfg := namedMountSetTestConfig(t, "bubble-alpha-1111111111111111", namespacingTestPreset())

	ms, err := MountSetFor(cfg.Name, cfg)
	require.NoError(t, err)

	require.Equal(t, containerPathsOf(ms), vmPathsOf(ms),
		"in per-project mode the VM path equals the container path, as before namespacing")
	for _, p := range vmPathsOf(ms) {
		require.NotContains(t, p, "/credentials/", "per-project mode must not namespace")
	}
}

func TestToScript_UsesNamespacedVMPath(t *testing.T) {
	cfg := namedMountSetTestConfig(t, "bubble-alpha-1111111111111111", namespacingTestPreset())

	ms, err := MountSetFor(SharedVMName, cfg)
	require.NoError(t, err)
	script := ms.ToScript()

	for _, p := range vmPathsOf(ms) {
		require.Contains(t, script, p)
	}
	for _, p := range containerPathsOf(ms) {
		require.NotContains(t, script, "'"+p+"'",
			"the script must never touch the container path %q — it exists only inside the container", p)
	}
}

func TestMountSetFor_BareDefaultIsEmptyAndNeedsNoUIDCache(t *testing.T) {
	cfg := config.Config{MainRepo: "proj", Name: "bubble-x", SandboxDir: t.TempDir(), ContainerdUser: "wanderer"}

	ms, err := MountSetFor("bubble-x", cfg)
	require.NoError(t, err)
	require.Empty(t, ms.Files)
	require.Empty(t, ms.Directories)
	require.Equal(t, "set -e\n", ms.ToScript(), "a bare sandbox provisions no credential paths")
}

func TestMountSetFor_BuildsFromPresetsInSelectionOrder(t *testing.T) {
	first := preset.New("alpha", []preset.Mount{
		{Path: ".alpha", Kind: "dir", Mode: "0700"},
		{Path: ".alpha.json", Kind: "file", Mode: "0600", Init: "{}"},
	}, nil, "echo a", "", "alpha", nil)
	second := preset.New("beta", []preset.Mount{
		{Path: ".beta", Kind: "dir", Mode: "0755"},
	}, nil, "echo b", "", "beta", nil)

	cfg := mountSetTestConfig(t, first, second)
	ms, err := MountSetFor("bubble-x", cfg)
	require.NoError(t, err)

	require.Len(t, ms.Directories, 2)
	require.Equal(t, "/home/wanderer/.alpha", ms.Directories[0].ContainerEntry.Path)
	require.Equal(t, "/home/wanderer/.alpha", ms.Directories[0].VMPath)
	require.Equal(t, 0o700, ms.Directories[0].ContainerEntry.Permission)
	require.Equal(t, "1001:1001", ms.Directories[0].ContainerEntry.Owner)
	require.Equal(t, "/home/wanderer/.beta", ms.Directories[1].ContainerEntry.Path)
	require.Equal(t, 0o755, ms.Directories[1].ContainerEntry.Permission)

	require.Len(t, ms.Files, 1)
	require.Equal(t, "/home/wanderer/.alpha.json", ms.Files[0].ContainerEntry.Path)
	require.Equal(t, 0o600, ms.Files[0].ContainerEntry.Permission)
	require.Equal(t, []byte("{}"), ms.Files[0].InitContent)
}

func TestMountSetFor_ReproducesClaudeCodeCredentialPaths(t *testing.T) {
	p, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)

	cfg := mountSetTestConfig(t, p)
	ms, err := MountSetFor("bubble-x", cfg)
	require.NoError(t, err)

	require.Len(t, ms.Directories, 1)
	require.Equal(t, "/home/wanderer/.claude", ms.Directories[0].ContainerEntry.Path)
	require.Equal(t, 0o700, ms.Directories[0].ContainerEntry.Permission)

	require.Len(t, ms.Files, 2)
	require.Equal(t, "/home/wanderer/.claude.json", ms.Files[0].ContainerEntry.Path)
	require.Equal(t, 0o600, ms.Files[0].ContainerEntry.Permission)
	require.Equal(t, []byte("{}"), ms.Files[0].InitContent)

	require.Equal(t, "/home/wanderer/.claude/settings.json", ms.Files[1].ContainerEntry.Path)
	require.Equal(t, 0o600, ms.Files[1].ContainerEntry.Permission)
	require.JSONEq(t, `{"tui": "default"}`, string(ms.Files[1].InitContent))
}

func TestMountSetFor_RejectsUnknownKindAndBadMode(t *testing.T) {
	badKind := preset.New("alpha", []preset.Mount{{Path: ".x", Kind: "socket", Mode: "0700"}}, nil, "echo a", "", "alpha", nil)
	_, err := MountSetFor("bubble-x", mountSetTestConfig(t, badKind))
	require.Error(t, err)
	require.Contains(t, err.Error(), `kind "socket" is not dir or file`)

	badMode := preset.New("alpha", []preset.Mount{{Path: ".x", Kind: "dir", Mode: "0899"}}, nil, "echo a", "", "alpha", nil)
	_, err = MountSetFor("bubble-x", mountSetTestConfig(t, badMode))
	require.Error(t, err)
	require.Contains(t, err.Error(), "is not an octal file mode")
}

func TestMountSetFor_ReValidatesPresetsBuiltOutsideALoader(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    preset.Preset
	}{
		{"metacharacters in a mount path",
			preset.New("evil", []preset.Mount{{Path: ".claude$(id)", Kind: "dir", Mode: "0700"}}, nil, "echo a", "", "evil", nil)},
		{"quote in a mount path",
			preset.New("evil", []preset.Mount{{Path: ".claude'; id; '", Kind: "dir", Mode: "0700"}}, nil, "echo a", "", "evil", nil)},
		{"escaping mount path",
			preset.New("evil", []preset.Mount{{Path: "../../etc", Kind: "dir", Mode: "0700"}}, nil, "echo a", "", "evil", nil)},
		{"absolute mount path",
			preset.New("evil", []preset.Mount{{Path: "/etc/shadow", Kind: "file", Mode: "0600"}}, nil, "echo a", "", "evil", nil)},
		{"setuid mode",
			preset.New("evil", []preset.Mount{{Path: ".claude", Kind: "dir", Mode: "4755"}}, nil, "echo a", "", "evil", nil)},
		{"invalid preset name",
			preset.New("Evil Name", []preset.Mount{{Path: ".claude", Kind: "dir", Mode: "0700"}}, nil, "echo a", "", "evil", nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := MountSetFor("bubble-x", mountSetTestConfig(t, tc.p))
			require.Error(t, err, "an unvalidated preset must not reach the script generator")
			require.Contains(t, err.Error(), "bubble: error:")
		})
	}
}

func TestMountSetAddFile_AppendsEntry(t *testing.T) {
	var ms MountSet

	ms.AddFile("/container/config", "/vm/config", 0o640, "1000:1000", []byte("hello"))

	require.Len(t, ms.Files, 1)
	require.Equal(t, "/container/config", ms.Files[0].ContainerEntry.Path)
	require.Equal(t, 0o640, ms.Files[0].ContainerEntry.Permission)
	require.Equal(t, "1000:1000", ms.Files[0].ContainerEntry.Owner)
	require.Equal(t, "/vm/config", ms.Files[0].VMPath)
	require.Equal(t, []byte("hello"), ms.Files[0].InitContent)
}

func TestMountSetAddDirectory_AppendsEntry(t *testing.T) {
	var ms MountSet

	ms.AddDirectory("/container/data", "/vm/data", 0o755, "1000:1000")

	require.Len(t, ms.Directories, 1)
	require.Equal(t, "/container/data", ms.Directories[0].ContainerEntry.Path)
	require.Equal(t, 0o755, ms.Directories[0].ContainerEntry.Permission)
	require.Equal(t, "1000:1000", ms.Directories[0].ContainerEntry.Owner)
}

func TestMountSetToScript_IncludesDirectoriesFilesAndOwners(t *testing.T) {
	var ms MountSet
	ms.AddDirectory("/etc/bubble", "/vm/etc/bubble", 0o755, "1000:1000")
	ms.AddFile("/etc/bubble/config", "/vm/etc/bubble/config", 0o600, "1000:1000", []byte("line1\nline2"))

	script := ms.ToScript()

	require.Contains(t, script, "set -e\n")
	require.Contains(t, script, "mkdir -p -m 0755 '/vm/etc/bubble'\n")
	require.Contains(t, script, "chown -R '1000:1000' '/vm/etc/bubble'\n",
		"IN-05: the owner is single-quoted like every other interpolated value")
	require.Contains(t, script, "if [ ! -f '/vm/etc/bubble/config' ]; then")
	require.Contains(t, script, "printf '%s' 'line1\nline2' > '/vm/etc/bubble/config'")
	require.Contains(t, script, "chmod 0600 '/vm/etc/bubble/config'")
	require.Contains(t, script, "chown -h '1000:1000' '/vm/etc/bubble/config'\n",
		"IN-03: a file mount is chown'd without -R — it may have become a directory — and with -h, because plain chown dereferences")
	require.NotContains(t, script, "chown -R '1000:1000' '/vm/etc/bubble/config'")

	require.NotContains(t, script, "'/etc/bubble'",
		"the script must never name the container path — it provisions the VM path")
	require.NotContains(t, script, "'/etc/bubble/config'")
}

func TestMountSetToScript_GuardsAgainstSymlinkTargets(t *testing.T) {
	var ms MountSet
	ms.AddDirectory("/c/dir", "/vm/dir", 0o700, "1000:1000")
	ms.AddFile("/c/file", "/vm/file", 0o600, "1000:1000", []byte("{}"))

	script := ms.ToScript()

	require.Contains(t, script, "if [ -L '/vm/dir' ];")
	require.Contains(t, script, "if [ -L '/vm/file' ];")

	lines := strings.Split(script, "\n")
	guardIdx, mkdirIdx := -1, -1
	for i, l := range lines {
		if strings.HasPrefix(l, "if [ -L '/vm/dir' ]") {
			guardIdx = i
		}
		if strings.HasPrefix(l, "mkdir -p -m 0700 '/vm/dir'") {
			mkdirIdx = i
		}
	}
	require.NotEqual(t, -1, guardIdx)
	require.NotEqual(t, -1, mkdirIdx)
	require.Less(t, guardIdx, mkdirIdx, "the symlink guard must precede mkdir -p")
}

func TestMountSetFor_RejectsAHostileSandboxNameInSharedMode(t *testing.T) {
	for _, name := range []string{
		".",
		"",
		"bubble-a\nrm -rf /",
		"bubble-a; id",
		"bubble-a$(id)",
		"Bubble-Alpha",
	} {
		t.Run(name, func(t *testing.T) {
			cfg := namedMountSetTestConfig(t, name, namespacingTestPreset())
			_, err := MountSetFor(SharedVMName, cfg)
			require.Error(t, err, "%q must not become a credential-namespace segment", name)
			require.Contains(t, err.Error(), "bubble: error:")
		})
	}

	realName, err := naming.NameWithPostfix(t.TempDir())
	require.NoError(t, err)
	cfg := namedMountSetTestConfig(t, realName, namespacingTestPreset())
	ms, err := MountSetFor(SharedVMName, cfg)
	require.NoError(t, err, "the real %d-byte sandbox name %q must be accepted", len(realName), realName)
	require.NotEmpty(t, ms.Directories)

	loose := namedMountSetTestConfig(t, "Bubble-Alpha", namespacingTestPreset())
	_, err = MountSetFor(loose.Name, loose)
	require.NoError(t, err)
}

func TestToScript_GuardsEveryAncestorBelowRoot(t *testing.T) {
	cfg := namedMountSetTestConfig(t, "bubble-alpha-1111111111111111", namespacingTestPreset())

	ms, err := MountSetFor(SharedVMName, cfg)
	require.NoError(t, err)
	require.Equal(t, "/home/wanderer", ms.Root)

	script := ms.ToScript()
	root := "/home/wanderer"
	proj := root + "/credentials/bubble-alpha-1111111111111111"

	for _, ancestor := range []string{
		root + "/credentials",
		proj,
		proj + "/.config",
	} {
		guard := "if [ -L '" + ancestor + "' ];"
		require.Contains(t, script, guard, "%q is created by mkdir -p and must be guarded first", ancestor)

		firstUse := strings.Index(script, "mkdir -p '"+ancestor+"'")
		require.NotEqual(t, -1, firstUse, "%q must be created explicitly, not implicitly by a deeper mkdir -p", ancestor)
		require.Less(t, strings.Index(script, guard), firstUse,
			"the guard on %q must precede its mkdir", ancestor)
	}

	require.NotContains(t, script, "mkdir -p '"+root+"'\n")
	require.NotContains(t, script, "if [ -L '/home' ]")
}

func TestToScript_WithoutRootGuardsOnlyTheImmediateParent(t *testing.T) {
	var ms MountSet
	ms.AddFile("/c/file", "/vm/deep/nested/file", 0o600, "1000:1000", []byte("{}"))

	script := ms.ToScript()

	require.Contains(t, script, "if [ -L '/vm/deep/nested' ];")
	require.Contains(t, script, "mkdir -p '/vm/deep/nested'\n")
	require.NotContains(t, script, "if [ -L '/vm' ]")
	require.NotContains(t, script, "if [ -L '/vm/deep' ]")
}

func TestAncestorsToCreate(t *testing.T) {
	cases := []struct {
		name string
		root string
		p    string
		want []string
	}{
		{"below root walks every component", "/home/u", "/home/u/credentials/proj/.config/cursor",
			[]string{"/home/u/credentials", "/home/u/credentials/proj", "/home/u/credentials/proj/.config"}},
		{"parent is the root itself", "/home/u", "/home/u/.claude", nil},
		{"trailing slash on root", "/home/u/", "/home/u/.config/gh/hosts.yml",
			[]string{"/home/u/.config", "/home/u/.config/gh"}},
		{"no root falls back to the parent", "", "/vm/a/b/c", []string{"/vm/a/b"}},
		{"outside the root falls back to the parent", "/home/u", "/srv/a/b", []string{"/srv/a"}},
		{"a root-prefix string is not a root", "/home/u", "/home/user2/a/b", []string{"/home/user2/a"}},
		{"top level has no ancestor to create", "", "/a", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, ancestorsToCreate(tc.root, tc.p))
		})
	}
}

func TestToScript_ShellSafe(t *testing.T) {
	root := t.TempDir()

	evilLeaf := `$(touch pwned-subst)` + "`touch pwned-backtick`" + `;touch pwned-semi;"dq";'sq';\z;%s;%d;$HOME`
	evilDir := filepath.Join(root, evilLeaf)
	seedPath := filepath.Join(root, "seed")
	seed := `100% done $HOME ` + "`id`" + ` "q" 'sq' %s%d` + "\nsecond line\n"

	var ms MountSet
	ms.AddDirectory("/container/dir", evilDir, 0o700, "1000:1000")
	ms.AddFile("/container/seed", seedPath, 0o600, "1000:1000", []byte(seed))

	script := ms.ToScript()

	require.Contains(t, script, shellSingleQuote(evilDir))
	require.Contains(t, script, shellSingleQuote(seed))
	require.NotContains(t, script, `"`+evilDir+`"`, "the path must never be double-quoted")

	transcript := replayScript(t, root, script)

	require.Contains(t, transcript, "mkdir -p -m 0700 "+evilDir,
		"the path must reach mkdir as inert data, byte-for-byte")
	require.Contains(t, transcript, "chmod 0700 "+evilDir,
		"WR-01's converging chmod is a new interpolation and carries the same obligation")
	require.Contains(t, transcript, "chown -R 1000:1000 "+evilDir,
		"the owner is single-quoted too now, so it must still reach chown as one inert word")
	require.Contains(t, script, "chown -R "+shellSingleQuote("1000:1000"),
		"IN-05: Entry.Owner was the one value in ToScript not going through the escaper")

	for _, artifact := range []string{"pwned-subst", "pwned-backtick", "pwned-semi"} {
		_, statErr := os.Stat(filepath.Join(root, artifact))
		require.True(t, os.IsNotExist(statErr), "no command substitution may execute (%s)", artifact)
	}

	written, err := os.ReadFile(seedPath)
	require.NoError(t, err, "the seed file must have been created")
	require.Equal(t, seed, string(written),
		"seed content is a printf data argument, so %%s/%%d, $HOME and backticks stay literal")
}

func replayScript(t *testing.T, cwd, script string) string {
	t.Helper()
	return replayScriptStubbing(t, cwd, script, "mkdir", "chmod", "chown")
}

func replayScriptStubbing(t *testing.T, cwd, script string, stubbed ...string) string {
	t.Helper()
	binDir := t.TempDir()
	for _, name := range stubbed {
		stub := "#!/bin/sh\nprintf '%s' " + name + "; for a in \"$@\"; do printf ' %s' \"$a\"; done; printf '\\n'\n"
		require.NoError(t, os.WriteFile(filepath.Join(binDir, name), []byte(stub), 0o755))
	}

	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"))
	cmd.Dir = cwd
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "generated script must run cleanly: %s", out)
	return string(out)
}

func TestToScript_CreatesParentOfNestedFileMount(t *testing.T) {
	root := t.TempDir()
	seedPath := filepath.Join(root, "credentials", "bubble-alpha-1111111111111111", ".config", "gh", "hosts.yml")

	var ms MountSet
	ms.AddFile("/home/wanderer/.config/gh/hosts.yml", seedPath, 0o600, "1000:1000", []byte("github.com: {}\n"))

	replayScriptStubbing(t, root, ms.ToScript(), "chown")

	written, err := os.ReadFile(seedPath)
	require.NoError(t, err, "the nested seed file and its whole parent chain must have been created")
	require.Equal(t, "github.com: {}\n", string(written))
}

func TestMountSetFor_FileOnlyPresetCreatesItsParentInSharedMode(t *testing.T) {
	fileOnly := preset.New("gh-ish", []preset.Mount{
		{Path: ".config/gh/hosts.yml", Kind: "file", Mode: "0600", Init: "{}"},
	}, nil, "echo gh", "", "gh-ish", []byte("name: gh-ish\n"))

	for _, tc := range []struct {
		mode   string
		vmName string
		parent string
	}{
		{"shared", SharedVMName, "/home/wanderer/credentials/bubble-alpha-1111111111111111/.config/gh"},
		{"per-project", "bubble-alpha-1111111111111111", "/home/wanderer/.config/gh"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			cfg := namedMountSetTestConfig(t, "bubble-alpha-1111111111111111", fileOnly)
			ms, err := MountSetFor(tc.vmName, cfg)
			require.NoError(t, err)
			require.Empty(t, ms.Directories, "the preset declares no dir mount — nothing else can create the parent")

			script := ms.ToScript()
			mkdir := "mkdir -p '" + tc.parent + "'\n"
			require.Contains(t, script, mkdir)
			require.Less(t, strings.Index(script, mkdir), strings.Index(script, "printf '%s'"),
				"the parent must be created before the seed is written into it")
		})
	}
}

func TestMountSetToScript_OmitsChownWhenOwnerEmpty(t *testing.T) {
	var ms MountSet
	ms.AddDirectory("/etc/bubble", "/vm/etc/bubble", 0o755, "")
	ms.AddFile("/etc/bubble/config", "/vm/etc/bubble/config", 0o644, "", []byte("x"))

	script := ms.ToScript()

	require.NotContains(t, script, "chown",
		"no owner means no chown at all, in either loop and in any spelling")
}

func TestToScript_ConvergesModeOnAPathThatAlreadyExists(t *testing.T) {
	root := t.TempDir()
	dirPath := filepath.Join(root, "existing-dir")
	filePath := filepath.Join(root, "existing-file")

	require.NoError(t, os.MkdirAll(dirPath, 0o755))
	require.NoError(t, os.Chmod(dirPath, 0o755))
	require.NoError(t, os.WriteFile(filePath, []byte("already here"), 0o644))
	require.NoError(t, os.Chmod(filePath, 0o644))

	var ms MountSet
	ms.AddDirectory("/c/dir", dirPath, 0o700, "1000:1000")
	ms.AddFile("/c/file", filePath, 0o600, "1000:1000", []byte("seed"))

	replayScriptStubbing(t, root, ms.ToScript(), "chown")

	di, err := os.Stat(dirPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), di.Mode().Perm(),
		"a declared dir mode must converge, not only apply at creation")

	fi, err := os.Stat(filePath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), fi.Mode().Perm(),
		"a declared file mode must converge, not only apply at creation")

	body, err := os.ReadFile(filePath)
	require.NoError(t, err)
	require.Equal(t, "already here", string(body),
		"init content is written only when the file does not exist")
}

func replayScriptExpectingFailure(t *testing.T, cwd, script string) string {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	cmd.Dir = cwd
	out, err := cmd.CombinedOutput()
	require.Error(t, err, "the script must abort: %s", out)
	return string(out)
}

func TestToScript_DiagnosesAPathWhoseKindChangedBetweenLaunches(t *testing.T) {
	t.Run("declared dir, exists as a file", func(t *testing.T) {
		root := t.TempDir()
		p := filepath.Join(root, "x")
		require.NoError(t, os.WriteFile(p, []byte("left by an earlier preset"), 0o600))

		var ms MountSet
		ms.AddDirectory("/c/x", p, 0o700, "1000:1000")

		out := replayScriptExpectingFailure(t, root, ms.ToScript())
		require.Contains(t, out, "bubble: error: a preset declares")
		require.Contains(t, out, p)
		require.Contains(t, out, "as a directory, but it already exists as something else.")
		require.NotContains(t, out, "File exists",
			"the opaque mkdir failure is what this guard replaces")
	})

	t.Run("declared file, exists as a dir", func(t *testing.T) {
		root := t.TempDir()
		p := filepath.Join(root, "x")
		require.NoError(t, os.MkdirAll(p, 0o755))

		var ms MountSet
		ms.AddFile("/c/x", p, 0o600, "1000:1000", []byte("{}"))

		out := replayScriptExpectingFailure(t, root, ms.ToScript())
		require.Contains(t, out, "bubble: error: a preset declares")
		require.Contains(t, out, p)
		require.Contains(t, out, "as a regular file, but it already exists as a directory or another non-file.")
		require.NotContains(t, out, "Is a directory",
			"the opaque redirect failure is what this guard replaces")
	})

	t.Run("declared kind matches what exists", func(t *testing.T) {
		root := t.TempDir()
		dirPath := filepath.Join(root, "d")
		filePath := filepath.Join(root, "f")
		require.NoError(t, os.MkdirAll(dirPath, 0o700))
		require.NoError(t, os.WriteFile(filePath, []byte("x"), 0o600))

		var ms MountSet
		ms.AddDirectory("/c/d", dirPath, 0o700, "")
		ms.AddFile("/c/f", filePath, 0o600, "", []byte("{}"))

		replayScriptStubbing(t, root, ms.ToScript())
	})
}

func TestToScript_EmitsEachSharedAncestorExactlyOnce(t *testing.T) {
	cfg := namedMountSetTestConfig(t, "bubble-alpha-1111111111111111", namespacingTestPreset())

	ms, err := MountSetFor(SharedVMName, cfg)
	require.NoError(t, err)
	require.Len(t, vmPathsOf(ms), 3, "three mounts is what makes the repetition visible")

	script := ms.ToScript()

	for _, ancestor := range []string{
		"/home/wanderer/credentials",
		"/home/wanderer/credentials/bubble-alpha-1111111111111111",
	} {
		q := shellSingleQuote(ancestor)
		require.Equal(t, 1, strings.Count(script, "mkdir -p "+q+"\n"),
			"ancestor %q must be created once, not once per mount", ancestor)
		require.Equal(t, 1, strings.Count(script, symlinkGuard(q)),
			"ancestor %q must be guarded once", ancestor)
	}

	root := shellSingleQuote("/home/wanderer/credentials")
	require.Less(t, strings.Index(script, symlinkGuard(root)), strings.Index(script, "mkdir -p "+root+"\n"))

	for _, p := range vmPathsOf(ms) {
		require.Contains(t, script, symlinkGuard(shellSingleQuote(p)))
	}
}
