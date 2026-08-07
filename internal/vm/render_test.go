package vm

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/preset"
)

// synthetic presets, deliberately not the built-ins, so plan 19-03 can add
// cursor-agent.yaml without touching this file.
func syntheticPreset(t *testing.T, name string, pathEntries []string, install, verify string) preset.Preset {
	t.Helper()
	return preset.New(name, nil, pathEntries, install, verify, name, []byte("name: "+name+"\n"))
}

func renderTestConfig() config.Config {
	return config.Config{Name: "bubble-x", ContainerdUser: "wanderer"}
}

func renderDefault(t *testing.T, presets ...preset.Preset) string {
	t.Helper()
	cfg := renderTestConfig()
	cfg.Presets = presets
	out, err := renderDockerfile(cfg, renderOptions{
		RunUser:           cfg.ContainerdUser,
		Presets:           cfg.Presets,
		IncludeBaseLayers: true,
	})
	require.NoError(t, err)
	return string(out)
}

func lineIndex(t *testing.T, content, want string) int {
	t.Helper()
	for i, line := range strings.Split(content, "\n") {
		if strings.TrimSpace(line) == want {
			return i
		}
	}
	t.Fatalf("line %q not found in:\n%s", want, content)
	return -1
}

func TestRender_UserBeforePresetRuns(t *testing.T) {
	p := syntheticPreset(t, "alpha", nil, "echo install-alpha", "echo verify-alpha")
	out := renderDefault(t, p)

	userIdx := lineIndex(t, out, "USER wanderer")
	installIdx := lineIndex(t, out, "RUN sh -eu /tmp/00-alpha.install.sh")
	verifyIdx := lineIndex(t, out, "RUN sh -eu /tmp/00-alpha.verify.sh")

	require.Less(t, userIdx, installIdx, "USER <run-user> must precede the first preset install layer (D-15)")
	require.Less(t, userIdx, verifyIdx, "USER <run-user> must precede every preset verify layer (D-15)")
	require.NotContains(t, out, "USER $RUN_USER", "the run user must be interpolated at render time, not left to ARG scoping")
}

func TestRender_LayerOrderAndPath(t *testing.T) {
	first := syntheticPreset(t, "alpha", []string{".local/bin", "shared/bin"}, "echo a", "echo va")
	second := syntheticPreset(t, "beta", []string{"shared/bin", ".beta/bin"}, "echo b", "echo vb")

	out := renderDefault(t, first, second)

	// One install RUN per preset, in selection order.
	aInstall := lineIndex(t, out, "RUN sh -eu /tmp/00-alpha.install.sh")
	bInstall := lineIndex(t, out, "RUN sh -eu /tmp/01-beta.install.sh")
	require.Less(t, aInstall, bInstall, "install layers must follow selection order")
	require.Equal(t, 2, strings.Count(out, ".install.sh\n")/2, "exactly one COPY+RUN install pair per preset")

	// Verify RUNs come after every install RUN, also in selection order.
	aVerify := lineIndex(t, out, "RUN sh -eu /tmp/00-alpha.verify.sh")
	bVerify := lineIndex(t, out, "RUN sh -eu /tmp/01-beta.verify.sh")
	require.Less(t, bInstall, aVerify, "verify layers must come after every install layer")
	require.Less(t, aVerify, bVerify, "verify layers must follow selection order")

	// PATH hoisted exactly once, first-wins dedup, selection order preserved.
	require.Equal(t, 1, strings.Count(out, "ENV PATH="), "PATH must be hoisted into a single ENV")
	require.Contains(t, out,
		`ENV PATH="/home/wanderer/.local/bin:/home/wanderer/shared/bin:/home/wanderer/.beta/bin:$PATH"`)

	pathIdx := lineIndex(t, out,
		`ENV PATH="/home/wanderer/.local/bin:/home/wanderer/shared/bin:/home/wanderer/.beta/bin:$PATH"`)
	require.Less(t, pathIdx, aInstall, "the hoisted PATH must precede the first install layer")

	// Bubble emits the COPY, never the preset (D-03).
	require.Contains(t, out, "COPY 00-alpha.install.sh /tmp/00-alpha.install.sh")
	require.Contains(t, out, "COPY 01-beta.verify.sh /tmp/01-beta.verify.sh")
}

func TestRender_BareDefaultHasNoPresetLayers(t *testing.T) {
	out := renderDefault(t)

	require.NotContains(t, out, "ENV PATH=", "a bare image carries no preset-derived PATH")
	require.NotContains(t, out, ".install.sh")
	require.NotContains(t, out, ".verify.sh")
	require.NotContains(t, out, "COPY ")
	require.NotContains(t, out, ".bashrc", "no .bashrc PATH append without presets")

	// The base contract survives.
	require.Contains(t, out, "USER wanderer")
	require.Contains(t, out, "ENV LANG=C.UTF-8")
	require.Contains(t, out, `ENV BUBBLE_DIR="/home/$RUN_USER/bubble"`)
	require.Contains(t, out, "WORKDIR $BUBBLE_DIR")
	require.Contains(t, out, "useradd -m -s /bin/bash")
}

func TestRender_ScriptsAreNeverInlined(t *testing.T) {
	p := syntheticPreset(t, "alpha", nil, "echo secret-install-body", "echo secret-verify-body")
	out := renderDefault(t, p)

	require.NotContains(t, out, "secret-install-body", "install bodies are COPY'd as files, never inlined into a RUN")
	require.NotContains(t, out, "secret-verify-body")

	files := presetScriptFiles([]preset.Preset{p})
	require.Len(t, files, 2)
	require.Equal(t, "00-alpha.install.sh", files[0].Name)
	require.Equal(t, "echo secret-install-body\n", string(files[0].Content))
	require.Equal(t, "00-alpha.verify.sh", files[1].Name)
	require.Equal(t, "echo secret-verify-body\n", string(files[1].Content))
}

func TestRender_OmitsScriptFilesForEmptyScripts(t *testing.T) {
	mountsOnly := preset.New("mounty", []preset.Mount{{Path: ".m", Kind: "dir", Mode: "0700"}}, nil, "", "", "mounty", []byte("name: mounty\n"))
	require.Empty(t, presetScriptFiles([]preset.Preset{mountsOnly}))

	out := renderDefault(t, mountsOnly)
	require.NotContains(t, out, "mounty")
}

func TestRender_RejectsNewlineInDockerfilePositions(t *testing.T) {
	cfg := renderTestConfig()

	cases := []struct {
		name string
		p    preset.Preset
	}{
		{"name", preset.New("bad\nRUN touch /pwned", nil, nil, "echo hi", "", "bad", nil)},
		{"path entry", preset.New("ok", nil, []string{"bin\nRUN touch /pwned"}, "echo hi", "", "ok", nil)},
		{"mount path", preset.New("ok", []preset.Mount{{Path: ".x\nRUN touch /pwned", Kind: "dir", Mode: "0700"}}, nil, "echo hi", "", "ok", nil)},
		{"carriage return", preset.New("bad\rx", nil, nil, "echo hi", "", "bad", nil)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := renderDockerfile(cfg, renderOptions{
				RunUser:           "wanderer",
				Presets:           []preset.Preset{tc.p},
				IncludeBaseLayers: true,
			})
			require.Error(t, err)
			require.Contains(t, err.Error(), "must not contain a newline")
		})
	}
}

// rejectDockerfileUnsafe checks only for \n and \r, so a `"` in a path entry
// reached `ENV PATH="%s:$PATH"` unescaped when the Preset came from preset.New
// rather than a loader.
func TestRender_ReValidatesPresetsBuiltOutsideALoader(t *testing.T) {
	cfg := renderTestConfig()

	for _, tc := range []struct {
		name string
		p    preset.Preset
	}{
		{"quote in a path entry breaks out of ENV PATH",
			preset.New("ok", nil, []string{`bin" ENV FOO="`}, "echo hi", "", "ok", nil)},
		{"command substitution in a path entry",
			preset.New("ok", nil, []string{"bin$(id)"}, "echo hi", "", "ok", nil)},
		{"absolute path entry escapes the home-relative contract",
			preset.New("ok", nil, []string{"/usr/bin"}, "echo hi", "", "ok", nil)},
		{"invalid preset name reaches the script filename",
			preset.New("Bad Name", nil, nil, "echo hi", "", "ok", nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, opts := range []renderOptions{
				{RunUser: "wanderer", Presets: []preset.Preset{tc.p}, IncludeBaseLayers: true},
				{RunUser: "wanderer", Presets: []preset.Preset{tc.p}, FromRef: "base:latest", IncludeBaseLayers: false},
			} {
				out, err := renderDockerfile(cfg, opts)
				require.Error(t, err, "IncludeBaseLayers=%v must reject it", opts.IncludeBaseLayers)
				require.Contains(t, err.Error(), "bubble: error:")
				require.Nil(t, out)
			}
		})
	}
}

func TestRender_MultilineScriptBodiesAreAllowed(t *testing.T) {
	p := syntheticPreset(t, "alpha", nil, "set -e\necho one\necho two\n", "")
	out := renderDefault(t, p)
	require.Contains(t, out, "RUN sh -eu /tmp/00-alpha.install.sh")

	files := presetScriptFiles([]preset.Preset{p})
	require.Len(t, files, 1)
	require.Equal(t, "set -e\necho one\necho two\n", string(files[0].Content))
}

// Stage 1 is ALWAYS the user's file verbatim on the `-f` path — the renderer is
// never consulted for it, however many presets are selected. This is the
// literal expression of Phase 8's "raw build, no injected contract"; the preset
// layers live in a separate rendered artifact (stage 2), never in the user's.
func TestResolveDockerfileBytes_StageOneIsAlwaysRaw(t *testing.T) {
	cfg := renderTestConfig()

	// Default path: reaches the renderer with base layers included.
	out, err := resolveDockerfileBytes(cfg)
	require.NoError(t, err)
	require.Contains(t, string(out), "USER wanderer")

	// `-f` path: returns the user's bytes raw, never touching the renderer.
	path := t.TempDir() + "/My.Dockerfile"
	require.NoError(t, os.WriteFile(path, []byte("FROM debian:bookworm-slim\n"), 0o644))
	cfg.DockerfilePath = path
	cfg.Presets = []preset.Preset{syntheticPreset(t, "alpha", nil, "echo a", "")}
	raw, err := resolveDockerfileBytes(cfg)
	require.NoError(t, err)
	require.Equal(t, "FROM debian:bookworm-slim\n", string(raw))
}

func renderStageTwoFor(t *testing.T, fromRef string, presets ...preset.Preset) string {
	t.Helper()
	cfg := renderTestConfig()
	cfg.Presets = presets
	out, err := renderDockerfile(cfg, renderOptions{
		FromRef:           fromRef,
		RunUser:           cfg.ContainerdUser,
		Presets:           cfg.Presets,
		IncludeBaseLayers: false,
	})
	require.NoError(t, err)
	return string(out)
}

// D-15 / T-19-04: stage 1 may end on any USER — commonly root. Stage 2 must
// re-assert the run user immediately after its FROM, before anything else, or
// every preset install writes root-owned artifacts into the run user's home.
func TestRender_StageTwoUserBeforePresetRuns(t *testing.T) {
	first := syntheticPreset(t, "alpha", []string{".local/bin"}, "echo a", "echo va")
	second := syntheticPreset(t, "beta", nil, "echo b", "")
	out := renderStageTwoFor(t, "bubble-agent-base", first, second)

	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	require.Equal(t, "FROM bubble-agent-base", lines[0], "stage 2 starts at the stage-1 image")
	require.Equal(t, "USER wanderer", lines[1],
		"USER <run-user> must come immediately after the FROM, before the hoisted PATH and every preset layer (D-15)")

	userIdx := lineIndex(t, out, "USER wanderer")
	require.Less(t, userIdx, lineIndex(t, out, "RUN sh -eu /tmp/00-alpha.install.sh"))
	require.Less(t, userIdx, lineIndex(t, out, "RUN sh -eu /tmp/01-beta.install.sh"))
	require.Less(t, userIdx, lineIndex(t, out, "RUN sh -eu /tmp/00-alpha.verify.sh"))
	require.Equal(t, 1, strings.Count(out, "USER "), "exactly one USER instruction")

	// Selection order, installs before verifies, PATH hoisted once, ahead of
	// the first install — the same rules the default path obeys, because the
	// same function emits them.
	require.Less(t, lineIndex(t, out, "RUN sh -eu /tmp/00-alpha.install.sh"),
		lineIndex(t, out, "RUN sh -eu /tmp/01-beta.install.sh"))
	require.Less(t, lineIndex(t, out, "RUN sh -eu /tmp/01-beta.install.sh"),
		lineIndex(t, out, "RUN sh -eu /tmp/00-alpha.verify.sh"))
	require.Equal(t, 1, strings.Count(out, "ENV PATH="))
	require.Less(t, lineIndex(t, out, `ENV PATH="/home/wanderer/.local/bin:$PATH"`),
		lineIndex(t, out, "RUN sh -eu /tmp/00-alpha.install.sh"))

	// T-19-15: stage 2 never re-creates the run user and never re-runs bubble's
	// base package installs or git config over someone else's image.
	require.NotContains(t, out, "useradd")
	require.NotContains(t, out, "apt-get")
	require.NotContains(t, out, "git config")

	// The WORKDIR tail, so a sandbox layered over a custom image still lands in
	// the bubble workspace.
	require.Contains(t, out, `ENV BUBBLE_DIR="/home/wanderer/bubble"`)
	require.Contains(t, out, "WORKDIR $BUBBLE_DIR")
}

func TestRender_StageTwoRequiresABaseRef(t *testing.T) {
	cfg := renderTestConfig()
	for _, ref := range []string{"", "   "} {
		_, err := renderDockerfile(cfg, renderOptions{RunUser: "wanderer", FromRef: ref, IncludeBaseLayers: false})
		require.Error(t, err)
		require.Contains(t, err.Error(), "without a base image reference")
	}

	_, err := renderDockerfile(cfg, renderOptions{RunUser: "wanderer", FromRef: "x\nRUN touch /pwned", IncludeBaseLayers: false})
	require.Error(t, err)
	require.Contains(t, err.Error(), "must not contain a newline")
}

// rejectDockerfileUnsafe covers every preset-authored value but not the run
// user, which reaches `USER %s`, the hoisted `ENV PATH` and stage two's
// `ENV BUBBLE_DIR` — and is the "/home/<run-user>" containment root besides.
// ContainerdUser is a constant today; this is what stops a future --run-user
// flag from opening a Dockerfile injection and widening that root at once.
func TestRender_RejectsAMalformedRunUser(t *testing.T) {
	cfg := renderTestConfig()
	p := syntheticPreset(t, "alpha", []string{".local/bin"}, "echo a", "")

	for _, runUser := range []string{
		"wanderer\nRUN touch /pwned", // opens a new Dockerfile instruction
		"wanderer\rRUN touch /pwned",
		`wanderer"`, // closes the ENV PATH quote
		"../root",   // widens the credential containment root
		"Wanderer",  // not a valid identifier
		"has space",
	} {
		t.Run(runUser, func(t *testing.T) {
			for _, opts := range []renderOptions{
				{RunUser: runUser, Presets: []preset.Preset{p}, IncludeBaseLayers: true},
				{RunUser: runUser, Presets: []preset.Preset{p}, FromRef: "base:latest", IncludeBaseLayers: false},
			} {
				out, err := renderDockerfile(cfg, opts)
				require.Error(t, err, "IncludeBaseLayers=%v must reject %q", opts.IncludeBaseLayers, runUser)
				require.Contains(t, err.Error(), "bubble: error:")
				require.Nil(t, out)
			}
		})
	}

	// The real run user still renders on both branches.
	require.Contains(t, renderDefault(t, p), "USER wanderer\n")
	require.Contains(t, renderStageTwoFor(t, "bubble-agent-base", p), "USER wanderer\n")
}

// One function decides where USER goes, so the two branches cannot diverge on
// D-15. This asserts the shared block appears verbatim in both outputs.
func TestRender_BothBranchesShareTheUserAndPresetBlock(t *testing.T) {
	p := syntheticPreset(t, "alpha", []string{".local/bin"}, "echo a", "echo va")
	block := userAndPresetLayers([]preset.Preset{p}, "wanderer")

	require.True(t, strings.HasPrefix(block, "USER wanderer\n"))
	require.Contains(t, renderDefault(t, p), block, "the default path emits the shared block verbatim")
	require.Contains(t, renderStageTwoFor(t, "bubble-agent-base", p), block, "stage 2 emits the same shared block verbatim")
}

func TestSelectionDisplay(t *testing.T) {
	require.Equal(t, "", selectionDisplay(nil))

	a := syntheticPreset(t, "alpha", nil, "echo a", "")
	b := syntheticPreset(t, "beta", nil, "echo b", "")
	require.Equal(t, "alpha", selectionDisplay([]preset.Preset{a}))
	require.Equal(t, "alpha, beta", selectionDisplay([]preset.Preset{a, b}))
	require.Equal(t, "beta, alpha", selectionDisplay([]preset.Preset{b, a}),
		"line 3 records the CLI selection order, not a sorted or set order")
}

func TestSelectionDescriptor_CoversRefAndContent(t *testing.T) {
	a := preset.New("alpha", nil, nil, "echo a", "", "alpha", []byte("name: alpha\ninstall: echo a\n"))
	aChanged := preset.New("alpha", nil, nil, "echo b", "", "alpha", []byte("name: alpha\ninstall: echo b\n"))
	b := preset.New("beta", nil, nil, "echo a", "", "beta", []byte("name: alpha\ninstall: echo a\n"))

	require.Empty(t, selectionDescriptor(nil))
	require.NotEqual(t, selectionDescriptor([]preset.Preset{a}), selectionDescriptor([]preset.Preset{aChanged}),
		"a change to a preset's file contents must move the descriptor")
	require.NotEqual(t, selectionDescriptor([]preset.Preset{a}), selectionDescriptor([]preset.Preset{b}),
		"a change to a preset's source ref must move the descriptor")
	require.NotEqual(t, selectionDescriptor([]preset.Preset{a, b}), selectionDescriptor([]preset.Preset{b, a}),
		"the descriptor must be order-sensitive")
}
