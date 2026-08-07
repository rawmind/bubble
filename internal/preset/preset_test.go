package preset

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("testdata", name))
	require.NoError(t, err)
	return p
}

func TestBuiltinClaudeCode_Decodes(t *testing.T) {
	p, err := LoadBuiltin("claude-code")
	require.NoError(t, err)

	require.Equal(t, "claude-code", p.Name)
	require.Equal(t, "claude-code", p.SourceRef())
	require.NotEmpty(t, p.SourceBytes(), "source bytes feed the image source hash and must be the literal file")
	require.Contains(t, string(p.SourceBytes()), "name: claude-code")

	require.Contains(t, p.Install, "npm install -g @anthropic-ai/claude-code")
	require.Contains(t, p.Verify, "claude --version")

	require.Len(t, p.Mounts, 2)

	require.Equal(t, ".claude", p.Mounts[0].Path)
	require.Equal(t, "dir", p.Mounts[0].Kind)
	mode0, err := p.Mounts[0].ParsedMode()
	require.NoError(t, err)
	require.Equal(t, 0o700, mode0)

	require.Equal(t, ".claude.json", p.Mounts[1].Path)
	require.Equal(t, "file", p.Mounts[1].Kind)
	require.Equal(t, "{}", p.Mounts[1].Init)
	mode1, err := p.Mounts[1].ParsedMode()
	require.NoError(t, err)
	require.Equal(t, 0o600, mode1)

	for _, m := range p.Mounts {
		require.False(t, strings.HasPrefix(m.Path, "/"), "mount paths are home-relative (D-33), got %q", m.Path)
		require.NotContains(t, m.Path, "$", "mount paths must not carry shell variables, got %q", m.Path)
	}
}

func TestBuiltinNames_ListsEmbeddedStems(t *testing.T) {
	require.Contains(t, BuiltinNames(), "claude-code")
}

func TestLoadBuiltin_UnknownNamesBuiltins(t *testing.T) {
	_, err := LoadBuiltin("nope")
	require.Error(t, err)
	require.Contains(t, err.Error(), `unknown preset "nope"`)
	require.Contains(t, err.Error(), "claude-code")
}

func TestDecode_RejectsUnknownFields(t *testing.T) {
	_, err := Decode([]byte("name: x\ndockerfile: ./Dockerfile\n"), "x.yaml")
	require.Error(t, err)
	require.Contains(t, err.Error(), "x.yaml")
}

func TestDecode_EmptyDocumentIsNamedAndSentinel(t *testing.T) {
	_, err := Decode(nil, "empty.yaml")
	require.Error(t, err)
	require.Contains(t, err.Error(), `preset "empty.yaml" is empty`)
	require.ErrorIs(t, err, ErrEmptyDocument,
		"an empty document must be a named sentinel, never a surfaced io.EOF")
	require.False(t, errors.Is(err, os.ErrNotExist))
}

func TestDecode_KeepsSourceBytesVerbatim(t *testing.T) {
	raw := []byte("# comment kept\nname: x\ninstall: echo hi\n")
	p, err := Decode(raw, "x.yaml")
	require.NoError(t, err)
	require.Equal(t, raw, p.SourceBytes(), "source bytes must be the file, not a re-marshal")
}

func TestParsedMode_RejectsNonOctal(t *testing.T) {
	_, err := Mount{Path: ".x", Mode: "0999"}.ParsedMode()
	require.Error(t, err)

	_, err = Mount{Path: ".x", Mode: ""}.ParsedMode()
	require.Error(t, err)
}

// TestLoadFile_AcceptsValidMinimal is the positive control: whatever else the
// rejection table proves, the loader must still accept a well-formed preset
// file read off disk, with the resolved path as its provenance.
func TestLoadFile_AcceptsValidMinimal(t *testing.T) {
	path := fixture(t, "valid-minimal.yaml")
	p, err := LoadFile(path)
	require.NoError(t, err)
	require.Equal(t, "minimal", p.Name)
	require.Equal(t, path, p.SourceRef(), "a file preset's provenance is its resolved path")
	require.Contains(t, string(p.SourceBytes()), "name: minimal")
	require.Len(t, p.Mounts, 1)
}

func TestLoadFile_RejectsDirectory(t *testing.T) {
	_, err := LoadFile(filepath.Dir(fixture(t, "valid-minimal.yaml")))
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble: error:")
	require.Contains(t, err.Error(), "directory")
}

func TestLoadFile_RejectsMissingFile(t *testing.T) {
	_, err := LoadFile(fixture(t, "no-such-preset.yaml"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble: error: cannot read preset")
}

// TestLoad_Rejects is the malformed-input table. Every case is a real file on
// disk, because a user preset arrives as a file and the loader must reject it
// at exactly that boundary.
func TestLoad_Rejects(t *testing.T) {
	cases := []struct {
		file    string
		wants   []string
		comment string
	}{
		{
			file:    "unknown-field.yaml",
			wants:   []string{"bubble: error:", "mount"},
			comment: "a typo'd key must be an error, not a silently ignored field (D-24)",
		},
		{
			file:    "missing-name.yaml",
			wants:   []string{"bubble: error:", "name"},
			comment: "a preset without an identity cannot be deduplicated or reported",
		},
		{
			file:    "empty.yaml",
			wants:   []string{"bubble: error:", "is empty"},
			comment: "a zero-byte preset must say it is empty, never surface io.EOF",
		},
		{
			file:    "no-install-no-mounts.yaml",
			wants:   []string{"bubble: error:", "install", "mounts"},
			comment: "mounts: [] plus a blank install: asks the sandbox for nothing",
		},
		{
			file:    "bad-mode.yaml",
			wants:   []string{"bubble: error:", "mode", "0999"},
			comment: "0999 is not octal",
		},
		{
			file:    "bad-mode-nonoctal.yaml",
			wants:   []string{"bubble: error:", "mode", "abc"},
			comment: "abc is not a number at all",
		},
		{
			file:    "newline-name.yaml",
			wants:   []string{"bubble: error:", "name"},
			comment: "a newline in name: injects a Dockerfile instruction (T-19-02)",
		},
		{
			file:    "absolute-path.yaml",
			wants:   []string{"bubble: error:", "/home/wanderer/.claude"},
			comment: "the schema is home-relative; an absolute path is how a host path would be smuggled in (T-19-05)",
		},
		{
			file:    "dotdot-path.yaml",
			wants:   []string{"bubble: error:", ".."},
			comment: "a .. segment escapes the run user's home (T-19-03)",
		},
		{
			file:    "metachar-path.yaml",
			wants:   []string{"bubble: error:", "$(id"},
			comment: "a command substitution in a path is root RCE in the VM (T-19-01)",
		},
		{
			file:    "nfd-path.yaml",
			wants:   []string{"bubble: error:"},
			comment: "decomposed Unicode never reaches the containment check at all",
		},
	}

	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			_, err := LoadFile(fixture(t, tc.file))
			require.Error(t, err, tc.comment)
			for _, want := range tc.wants {
				require.Contains(t, err.Error(), want, tc.comment)
			}
		})
	}
}

// TestMountPathSafety is the charset + containment table. It runs against
// Validate directly so the accept cases are as visible as the reject cases:
// this validator is the second half of the T-19-01 mitigation (plan 19-01's
// single-quote escaper is the first), and neither half alone is the fix.
func TestMountPathSafety(t *testing.T) {
	const runUser = "wanderer"

	accepted := []string{
		".claude",
		".claude.json",
		".config/cursor",
		".local/share/x-1_2",
		".local/bin",
		"tools/bin",
	}
	for _, p := range accepted {
		t.Run("accept "+p, func(t *testing.T) {
			err := Validate(New("t", []Mount{{Path: p, Kind: "dir", Mode: "0700"}}, nil, "", "", "t.yaml", nil), runUser)
			require.NoError(t, err, "%q is an ordinary home-relative path and must be accepted", p)
		})
	}

	rejected := []struct {
		path string
		why  string
	}{
		{"/home/wanderer/.claude", "absolute — the schema is home-relative (D-33)"},
		{"/etc/passwd", "absolute, and outside the home entirely"},
		{"../../etc/passwd", ".. escapes the home (T-19-03)"},
		{".claude/../../../etc", ".. buried mid-path still escapes"},
		{"..", "bare .. is the shortest escape"},
		{".", "does not name anything under the home"},
		{"", "an empty mount path is a preflight error"},
		{".claude/$(id)", "command substitution → root RCE via sudo sh -c (T-19-01)"},
		{".claude/`id`", "backtick substitution → root RCE (T-19-01)"},
		{".claude;rm -rf /", "command separator"},
		{".claude\nUSER root", "newline → Dockerfile instruction injection (T-19-02)"},
		{".claude with space", "whitespace would word-split in the generated script"},
		{".claude'; id; '", "single quote — the escaper's own delimiter"},
		{".claude$HOME", "shell variable expansion"},
	}
	for _, tc := range rejected {
		t.Run("reject "+strings.ReplaceAll(tc.path, "/", "_"), func(t *testing.T) {
			err := Validate(New("t", []Mount{{Path: tc.path, Kind: "dir", Mode: "0700"}}, nil, "", "", "t.yaml", nil), runUser)
			require.Error(t, err, "%q must be rejected: %s", tc.path, tc.why)
			require.Contains(t, err.Error(), "bubble: error:", tc.why)
			if tc.path != "" {
				require.Contains(t, err.Error(), strconv.Quote(tc.path),
					"the error must name the offending path so the author can find it")
			}
		})
	}

	t.Run("reject the on-disk NFD fixture path", func(t *testing.T) {
		data, err := os.ReadFile(fixture(t, "nfd-path.yaml"))
		require.NoError(t, err)
		p, err := Decode(data, "nfd-path.yaml")
		require.NoError(t, err, "the NFD fixture must be well-formed YAML — the fault is the path, not the syntax")
		require.Len(t, p.Mounts, 1)
		require.NotEqual(t, ".café", p.Mounts[0].Path,
			"the fixture must be genuinely decomposed (e + U+0301), not precomposed — "+
				"the comparand is its NFC form, so a precomposed fixture would fail here")
		require.Contains(t, p.Mounts[0].Path, "́",
			"the fixture must carry a real combining diacritic so the allowlist meets multi-byte input")

		require.Error(t, Validate(p, runUser),
			"no normalization form survives the ASCII allowlist, so no normalization step can produce a .. the containment check did not see")
	})

	t.Run("PATH entries obey the same rules", func(t *testing.T) {
		ok := New("t", nil, []string{".local/bin"}, "echo hi", "", "t.yaml", nil)
		require.NoError(t, Validate(ok, runUser))

		bad := New("t", nil, []string{"/usr/bin:$(id)"}, "echo hi", "", "t.yaml", nil)
		err := Validate(bad, runUser)
		require.Error(t, err, "a PATH entry is rendered into an ENV instruction and is exactly as dangerous as a mount path")
		require.Contains(t, err.Error(), "bubble: error:")
	})

	t.Run("aggregates every offender rather than failing on the first", func(t *testing.T) {
		p := New("t", []Mount{
			{Path: "../a", Kind: "dir", Mode: "0700"},
			{Path: ".b$(id)", Kind: "nope", Mode: "0999"},
		}, []string{"../c"}, "echo hi", "", "t.yaml", nil)
		err := Validate(p, runUser)
		require.Error(t, err)
		require.GreaterOrEqual(t, strings.Count(err.Error(), "  • "), 4,
			"a preset author should see every fault at once, as the compose preflight does")
	})

	t.Run("a malformed run user cannot widen the containment root", func(t *testing.T) {
		err := Validate(New("t", []Mount{{Path: ".claude", Kind: "dir", Mode: "0700"}}, nil, "", "", "t.yaml", nil), "../root")
		require.Error(t, err)
		require.Contains(t, err.Error(), "bubble: error:")

		require.Error(t, ValidateRunUser("../root"))
		require.Error(t, ValidateRunUser(""))
		require.NoError(t, ValidateRunUser("wanderer"))
	})

	t.Run("init: is only meaningful on a file", func(t *testing.T) {
		err := Validate(New("t", []Mount{{Path: ".d", Kind: "dir", Mode: "0700", Init: "{}"}}, nil, "", "", "t.yaml", nil), runUser)
		require.Error(t, err)
		require.Contains(t, err.Error(), "init")

		// An empty init on a file is legal and seeds a zero-byte file.
		require.NoError(t, Validate(New("t", []Mount{{Path: ".f", Kind: "file", Mode: "0600", Init: ""}}, nil, "", "", "t.yaml", nil), runUser))
	})

	t.Run("kind and mode are required", func(t *testing.T) {
		err := Validate(New("t", []Mount{{Path: ".d", Kind: "", Mode: "0700"}}, nil, "", "", "t.yaml", nil), runUser)
		require.Error(t, err)
		require.Contains(t, err.Error(), "kind")

		err = Validate(New("t", []Mount{{Path: ".d", Kind: "dir", Mode: ""}}, nil, "", "", "t.yaml", nil), runUser)
		require.Error(t, err)
		require.Contains(t, err.Error(), "mode")

		err = Validate(New("t", []Mount{{Path: ".d", Kind: "dir", Mode: "7777"}}, nil, "", "", "t.yaml", nil), runUser)
		require.Error(t, err, "a mode above 0777 is not a file mode")
	})

	t.Run("name obeys a strict identifier charset", func(t *testing.T) {
		for _, bad := range []string{"", "Claude-Code", "-leading", "with space", "with/slash", "x\nUSER root", strings.Repeat("a", 33)} {
			err := Validate(New(bad, nil, nil, "echo hi", "", "t.yaml", nil), runUser)
			require.Error(t, err, "name %q must be rejected", bad)
			require.Contains(t, err.Error(), "name")
		}
		require.NoError(t, Validate(New("cursor-agent", nil, nil, "echo hi", "", "t.yaml", nil), runUser))
		require.NoError(t, Validate(New("a", nil, nil, "echo hi", "", "t.yaml", nil), runUser))
	})
}

// TestBuiltins holds every embedded preset to the same bar as a user file.
// D-01: there is one loader and one validator, and a built-in is a worked
// example of a user preset — so a built-in that could not be authored by a
// user would be a lie in the documentation.
func TestBuiltins(t *testing.T) {
	names := BuiltinNames()
	require.NotEmpty(t, names)

	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			p, err := LoadBuiltin(name)
			require.NoError(t, err, "every built-in must survive the strict decoder")
			require.Equal(t, name, p.Name, "a built-in's name: must equal its filename stem")
			require.NoError(t, Validate(p, "wanderer"),
				"a built-in must pass the identical validator a user file passes (D-01)")
		})
	}
}

func TestBuiltinCursorAgent_Decodes(t *testing.T) {
	p, err := LoadBuiltin("cursor-agent")
	require.NoError(t, err)

	require.Equal(t, "cursor-agent", p.Name)
	require.Equal(t, "cursor-agent", p.SourceRef())
	require.NoError(t, Validate(p, "wanderer"))

	require.Len(t, p.Mounts, 2)
	require.Equal(t, ".cursor", p.Mounts[0].Path)
	require.Equal(t, ".config/cursor", p.Mounts[1].Path)
	for _, m := range p.Mounts {
		require.Equal(t, "dir", m.Kind)
		mode, modeErr := m.ParsedMode()
		require.NoError(t, modeErr)
		require.Equal(t, 0o700, mode)
		require.Empty(t, m.Init, "a dir mount has nothing to seed")
	}

	require.Equal(t, []string{".local/bin"}, p.Path,
		"the cursor installer drops its binary in ~/.local/bin; without this entry the tool is installed but unreachable (D-02)")
}

// TestBuiltins_ReproduceLegacyHardcodedBehavior is the assumption-delta
// companion invariant for this phase's central generalization.
//
// Before this phase the sandbox image hardcoded four credential mounts, two
// tool installs, two verifies and one PATH append. Those are now data in two
// built-in presets, and D-27 promises the old behavior is exactly reproducible
// with `--preset claude-code --preset cursor-agent`.
//
// The expectations below are written as literals derived from the DELETED
// DefaultMountSet and Dockerfile, deliberately NOT read back out of the YAML —
// so editing a built-in cannot make this test agree with itself.
//
// A RED here does not mean "update the expectation". It means the
// generalization has drifted from the behavior it replaced: `--preset
// claude-code --preset cursor-agent` no longer reproduces the pre-phase
// sandbox, and D-27's promise is broken. Whoever made it red should say so out
// loud, in the phase that reintroduces or mutates the assumption.
func TestBuiltins_ReproduceLegacyHardcodedBehavior(t *testing.T) {
	const drift = "the two built-ins no longer reproduce the pre-phase hardcoded sandbox — D-27 promised `--preset claude-code --preset cursor-agent` is exactly the old behavior"

	claude, err := LoadBuiltin("claude-code")
	require.NoError(t, err)
	cursor, err := LoadBuiltin("cursor-agent")
	require.NoError(t, err)
	selection := []Preset{claude, cursor}

	// The four mounts the deleted DefaultMountSet built, home-relative.
	type mountFact struct {
		kind string
		mode int
		init string
	}
	wantMounts := map[string]mountFact{
		".claude":        {kind: "dir", mode: 0o700},
		".claude.json":   {kind: "file", mode: 0o600, init: "{}"},
		".cursor":        {kind: "dir", mode: 0o700},
		".config/cursor": {kind: "dir", mode: 0o700},
	}

	gotMounts := map[string]mountFact{}
	for _, p := range selection {
		for _, m := range p.Mounts {
			require.NotContains(t, gotMounts, m.Path, "%s: %q is declared twice across the selection", drift, m.Path)
			mode, modeErr := m.ParsedMode()
			require.NoError(t, modeErr)
			gotMounts[m.Path] = mountFact{kind: m.Kind, mode: mode, init: m.Init}
		}
	}
	require.Equal(t, wantMounts, gotMounts, "%s: the four credential mount paths, kinds, modes and seeds must match exactly", drift)

	// The single PATH entry, contributed by cursor-agent. The pre-phase image
	// spent two Dockerfile instructions on this (a .bashrc append and an ENV
	// PATH line); under D-02 they become one `path:` entry that the renderer
	// hoists. This asserts the entry; TestRender_LayerOrderAndPath asserts the
	// hoisting. Together they cover what the two deleted lines did.
	require.Equal(t, []string{".local/bin"}, HoistPaths(selection),
		"%s: exactly one PATH entry, contributed by cursor-agent", drift)

	installs := claude.Install + "\n" + cursor.Install
	require.Contains(t, installs, "npm install -g @anthropic-ai/claude-code", drift)
	require.Contains(t, installs, "curl -fsS https://cursor.com/install -o /tmp/cursor-install.sh", drift)
	require.Contains(t, installs, "bash /tmp/cursor-install.sh", drift)
	require.Contains(t, installs, "rm -f /tmp/cursor-install.sh", drift)

	verifies := claude.Verify + "\n" + cursor.Verify
	require.Contains(t, verifies, "command -v claude", drift)
	require.Contains(t, verifies, "command -v cursor-agent", drift)
}

func TestResolve_EmptySelection(t *testing.T) {
	got, err := Resolve(t.TempDir(), nil)
	require.NoError(t, err)
	require.Nil(t, got, "no --preset at all is a bare sandbox, not an error (D-10)")

	got, err = Resolve(t.TempDir(), []string{})
	require.NoError(t, err)
	require.Nil(t, got)
}

func TestResolve_RejectsEmptyAndCommaArguments(t *testing.T) {
	cwd := t.TempDir()

	_, err := Resolve(cwd, []string{"claude-code", ""})
	require.Error(t, err, `--preset "" can only be a scripting mistake`)
	require.Contains(t, err.Error(), "bubble: error:")
	require.Contains(t, err.Error(), "argument 2")

	_, err = Resolve(cwd, []string{"claude-code,cursor-agent"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "comma")
}

func TestResolve_BuiltinByName(t *testing.T) {
	got, err := Resolve(t.TempDir(), []string{"claude-code"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "claude-code", got[0].Name)
	require.Equal(t, "claude-code", got[0].SourceRef(), "a built-in's provenance is its bare name, not a path")
}

func TestResolve_UnknownNameListsBuiltinsAndHintsAtPathForm(t *testing.T) {
	cwd := t.TempDir()

	_, err := Resolve(cwd, []string{"nope"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "unknown preset")
	require.Contains(t, err.Error(), "claude-code", "the error must list what is available")

	// The single most likely mistake: a file sitting right there in cwd.
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "my-agent"), []byte("name: my-agent\ninstall: echo hi\n"), 0o600))
	_, err = Resolve(cwd, []string{"my-agent"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "./my-agent", "when a file of that name exists, suggest the path form")
}

func TestResolve_FileByPathRelativeToCwd(t *testing.T) {
	cwd := t.TempDir()
	rel := filepath.Join("nested", "my-agent.yaml")
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "nested"), 0o755))
	body := []byte("name: my-agent\nmounts:\n  - path: .my-agent\n    kind: dir\n    mode: \"0700\"\n")
	require.NoError(t, os.WriteFile(filepath.Join(cwd, rel), body, 0o600))

	got, err := Resolve(cwd, []string{"./" + filepath.ToSlash(rel)})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "my-agent", got[0].Name)
	require.Equal(t, filepath.Join(cwd, rel), got[0].SourceRef(),
		"a file preset's provenance is the resolved absolute path — it is what the marker records and the hash reads")
	require.Equal(t, body, got[0].SourceBytes())
}

func TestResolve_FileGoesThroughTheSameValidator(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "evil.yaml"),
		[]byte("name: evil\nmounts:\n  - path: .x/$(id)\n    kind: dir\n    mode: \"0700\"\n"), 0o600))

	_, err := Resolve(cwd, []string{"./evil.yaml"})
	require.Error(t, err, "a user file is untrusted input and must not get a weaker check than a built-in (D-01)")
	require.Contains(t, err.Error(), "bubble: error:")
	require.Contains(t, err.Error(), "$(id)")
}

func TestResolve_DuplicateIdentity(t *testing.T) {
	cwd := t.TempDir()

	t.Run("a repeated built-in names both positions", func(t *testing.T) {
		_, err := Resolve(cwd, []string{"claude-code", "claude-code"})
		require.Error(t, err)
		require.Contains(t, err.Error(), "bubble: error:")
		require.Contains(t, err.Error(), "argument 1")
		require.Contains(t, err.Error(), "argument 2")
		require.Contains(t, err.Error(), "claude-code")
	})

	t.Run("a file impersonating a built-in names both arguments", func(t *testing.T) {
		dup := fixture(t, "dup-claude-code.yaml")
		_, err := Resolve(cwd, []string{"claude-code", dup})
		require.Error(t, err, "identity is the decoded name: field, not the CLI argument string (D-11, T-19-13)")
		require.Contains(t, err.Error(), "bubble: error:")
		require.Contains(t, err.Error(), "claude-code")
		require.Contains(t, err.Error(), dup, "the error must name the file that collided")
	})

	t.Run("a distinct pair succeeds and preserves order", func(t *testing.T) {
		other := filepath.Join(cwd, "other.yaml")
		require.NoError(t, os.WriteFile(other, []byte("name: other\ninstall: echo hi\n"), 0o600))

		got, err := Resolve(cwd, []string{other, "claude-code"})
		require.NoError(t, err)
		require.Len(t, got, 2)
		require.Equal(t, "other", got[0].Name, "selection order is layer order, never sorted order")
		require.Equal(t, "claude-code", got[1].Name)
	})
}

func TestIsPathForm(t *testing.T) {
	for _, arg := range []string{"./my.yaml", "tools/my-agent.yaml", "my.yml", "my.yaml", "/abs/my.yaml", "a/b"} {
		require.True(t, IsPathForm(arg), "%q is a path", arg)
	}
	for _, arg := range []string{"claude-code", "cursor-agent", "nope", "x"} {
		require.False(t, IsPathForm(arg), "%q is a built-in name", arg)
	}
}

// TestPathHoisting_FirstWinsStable pins the D-02/D-11 ordering rule in the one
// place it is implemented, so the renderer and any future consumer cannot
// drift apart on it.
func TestPathHoisting_FirstWinsStable(t *testing.T) {
	a := New("a", nil, []string{".local/bin", "tools/bin"}, "", "", "a", nil)
	b := New("b", nil, []string{"tools/bin", ".cargo/bin", ".local/bin"}, "", "", "b", nil)

	require.Equal(t, []string{".local/bin", "tools/bin", ".cargo/bin"}, HoistPaths([]Preset{a, b}),
		"first occurrence in selection order wins; the later duplicate is dropped, and the result is stable, not sorted")

	require.Equal(t, []string{"tools/bin", ".cargo/bin", ".local/bin"}, HoistPaths([]Preset{b, a}),
		"reversing the selection reverses the result — the rule is order-preserving, not canonicalising")

	require.Nil(t, HoistPaths(nil))
	require.Nil(t, HoistPaths([]Preset{New("c", nil, []string{"", "   "}, "", "", "c", nil)}),
		"blank entries contribute nothing")
}
