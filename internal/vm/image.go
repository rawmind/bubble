package vm

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"bubble/internal/config"
	"bubble/internal/preset"
	"bubble/internal/subprocess"
)

//go:embed dockerfile/Dockerfile
var bubbleAgentDockerfile []byte

const imageMarkerVersion = "v3-presets"

const runContractProbeScript = `fail=0
if ! id -u %[1]s >/dev/null 2>&1; then echo MISSING_USER; fail=1; fi
if ! su -s /bin/sh %[1]s -c 'test -w /home/%[1]s' >/dev/null 2>&1; then echo HOME_NOT_WRITABLE; fail=1; fi
exit $fail`

func parseProbeFailures(out []byte) []string {
	known := []string{"MISSING_USER", "HOME_NOT_WRITABLE"}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		seen[strings.TrimSpace(line)] = true
	}
	var failures []string
	for _, tok := range known {
		if seen[tok] {
			failures = append(failures, tok)
		}
	}
	return failures
}

func probeChecklistError(cfg config.Config, failures []string) error {
	source := "the embedded Dockerfile"
	if cfg.DockerfilePath != "" {
		source = fmt.Sprintf("%q", cfg.DockerfilePath)
	}
	user := cfg.ContainerdUser
	home := "/home/" + user

	fail := map[string]bool{}
	for _, f := range failures {
		fail[f] = true
	}

	var b strings.Builder
	fmt.Fprintf(&b, "bubble: error: the image built from %s cannot run the sandbox. Fix your Dockerfile so that:\n", source)
	if fail["MISSING_USER"] {
		fmt.Fprintf(&b, "  - user %q must exist (e.g. RUN useradd -m -s /bin/bash %s)\n", user, user)
	}
	if fail["HOME_NOT_WRITABLE"] {
		fmt.Fprintf(&b, "  - %s must exist and be writable by %s\n", home, user)
	}
	fmt.Fprintf(&b, "bubble launches every sandbox as user %q with home %s.", user, home)
	return fmt.Errorf("%s", b.String())
}

func resolveDockerfileBytes(cfg config.Config) ([]byte, error) {
	if cfg.DockerfilePath == "" {
		return renderDockerfile(cfg, renderOptions{
			RunUser:           cfg.ContainerdUser,
			Presets:           cfg.Presets,
			IncludeBaseLayers: true,
		})
	}
	b, err := os.ReadFile(cfg.DockerfilePath)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not read custom Dockerfile %q: %w", cfg.DockerfilePath, err)
	}
	return b, nil
}

// maxDockerfileLine caps how long a single Dockerfile line may be before
// extractBaseImageRef gives up. bufio.Scanner's own default is 64 KiB, which a
// minified `RUN` one-liner can exceed without being exotic.
const maxDockerfileLine = 1 << 20

// extractBaseImageRef returns the image the Dockerfile's FINAL stage derives
// from, and it is a component of imageSourceHash — so a wrong or silently empty
// answer stops the hash distinguishing base-image changes.
//
// The LAST FROM, not the first: in a multi-stage build the first FROM names the
// builder stage, which is not what the produced image is based on. This is still
// an approximation — a final `FROM <earlier-stage-name>` names a stage rather
// than an image — but it tracks the right line, which the first FROM did not.
// Changing this moves the hash for existing multi-stage `-f` sandboxes, which
// costs them one rebuild.
//
// A scan failure degrades to "" and a warning. It deliberately does NOT veto the
// build: FromRef is a REDUNDANT hash input on the `-f` path, because
// imageSourceHash already digests Stage1 — the entire Dockerfile — so any change
// to the FROM line already moves the hash without it. Returning an error here
// made imageMarkerIsCurrent and buildImage both fail, so a Dockerfile with one
// line longer than maxDockerfileLine could not be built at all, even though
// BuildKit has no such limit and would have accepted it. Silently constant costs
// a redundant hash bit; fail-closed costs the user their sandbox.
func extractBaseImageRef(dockerfile []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(dockerfile))
	sc.Buffer(make([]byte, 0, 64*1024), maxDockerfileLine)

	last := ""
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.EqualFold(fields[0], "FROM") {
			last = fields[1]
		}
	}
	if err := sc.Err(); err != nil {
		slog.Warn("could not scan the Dockerfile for its FROM line; the base-image ref is omitted from the image source hash (the whole file is hashed regardless)",
			"err", err, "maxLine", maxDockerfileLine)
		return ""
	}
	return last
}

func imageSourceHash(stage1Bytes, stage2Bytes []byte, runUser, fromRef string, presets []preset.Preset) string {
	h := sha256.New()
	sep := func() { h.Write([]byte{0}) }
	h.Write([]byte(imageMarkerVersion))
	sep()
	h.Write(stage1Bytes)
	sep()
	h.Write(stage2Bytes)
	sep()
	h.Write([]byte("RUN_USER=" + runUser))
	sep()
	h.Write([]byte(fromRef))
	sep()
	h.Write(selectionDescriptor(presets))
	sep()
	return hex.EncodeToString(h.Sum(nil))
}

type imageSource struct {
	Stage1 []byte
	Stage2 []byte
	FromRef  string
	TwoStage bool
}

func imageSourceFor(vmName string, cfg config.Config) (imageSource, error) {
	stage1, err := resolveDockerfileBytes(cfg)
	if err != nil {
		return imageSource{}, err
	}
	src := imageSource{
		Stage1:   stage1,
		FromRef:  extractBaseImageRef(stage1),
		TwoStage: cfg.DockerfilePath != "" && len(cfg.Presets) > 0,
	}
	if !src.TwoStage {
		return src, nil
	}
	src.Stage2, err = renderDockerfile(cfg, renderOptions{
		FromRef:           baseImageTagFor(vmName, cfg),
		RunUser:           cfg.ContainerdUser,
		Presets:           cfg.Presets,
		IncludeBaseLayers: false,
	})
	if err != nil {
		return imageSource{}, err
	}
	return src, nil
}

func (s imageSource) Hash(cfg config.Config) string {
	return imageSourceHash(s.Stage1, s.Stage2, cfg.ContainerdUser, s.FromRef, cfg.Presets)
}

func imageBuildContextDir(tag string) string {
	return "/tmp/" + tag
}

// buildContextFileMode is the mode every staged build-context artifact must
// carry. `os.CreateTemp` makes files 0600, and that mode survives the whole
// chain — `limactl copy` preserves it into the VM, and BuildKit's `COPY`
// preserves it again into the image, where the file lands root-owned. The
// preset layers run their scripts as the non-root run user (D-15 puts `USER`
// ahead of them), so a 0600 script is unreadable there and `sh -eu /tmp/<s>.sh`
// dies with `cannot open ...: Permission denied` — dash exit 2, surfacing as a
// build failure on the RUN line. The scripts are only ever read, never
// executed directly, so read-for-all is the whole requirement.
const buildContextFileMode = 0o644

// stageBuildContextFile writes one build-context artifact to a host temp file
// and copies it into the VM's staging directory. The caller's deferred
// `sudo rm -rf <stagingDir>` removes every artifact staged this way.
func stageBuildContextFile(name, stagingDir string, f stagedFile) error {
	tmp, err := os.CreateTemp("", "bubble-agent-build-context-*")
	if err != nil {
		return fmt.Errorf("bubble: error: could not stage %s: %w", f.Name, err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(f.Content); err != nil {
		tmp.Close()
		return fmt.Errorf("bubble: error: could not stage %s: %w", f.Name, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("bubble: error: could not stage %s: %w", f.Name, err)
	}
	if err := os.Chmod(tmp.Name(), buildContextFileMode); err != nil {
		return fmt.Errorf("bubble: error: could not stage %s: %w", f.Name, err)
	}

	if out, err := runCopy(tmp.Name(), name+":"+stagingDir+"/"+f.Name); err != nil {
		return subprocess.WrapExitError("Failed to copy "+f.Name+" into VM", out, err)
	}
	return nil
}

// stageTwoDockerfileName is the build-context name of the rendered preset stage
// on the `-f` path. It lives in the same per-tag staging dir as stage 1's
// Dockerfile so the single deferred `sudo rm -rf` removes both (T-19-18).
const stageTwoDockerfileName = "Dockerfile.presets"

// fa02Signatures are the BuildKit diagnostics that identify an unresolved
// local `FROM` — the FA-02 failure mode (RESEARCH Pitfall 1, still OPEN).
var fa02Signatures = []string{
	"failed to resolve source metadata",
	"pull access denied",
	"docker.io/library/",
}

func fa02Hint(baseTag string, out []byte) string {
	text := string(out)
	matched := false
	for _, sig := range fa02Signatures {
		if strings.Contains(text, sig) {
			matched = true
			break
		}
	}
	if !matched {
		return ""
	}
	return fmt.Sprintf("\nbubble: note: the preset stage could not resolve %q, an image this build just produced locally.\n"+
		"This is the known BuildKit local-image resolution limit: buildkitd's OCI worker cannot read containerd-managed\n"+
		"images, and it defaults to the \"buildkit\" namespace while bubble builds in \"default\".\n"+
		"Workarounds, narrowest first: build stage 1 under `--namespace buildkit`; or configure\n"+
		"[worker.containerd] namespace = \"default\" in /etc/buildkit/buildkitd.toml and restart buildkitd.\n"+
		"Until then, `bubble shell -f <file>` without --preset still works.", baseTag)
}

func buildImage(name string, cfg config.Config) error {
	if sharedMode(name, cfg) {
		if err := preset.ValidateSandboxName(cfg.Name); err != nil {
			return err
		}
	}

	tag := imageTagFor(name, cfg)
	stagingDir := imageBuildContextDir(tag)
	quotedStagingDir := shellSingleQuote(stagingDir)

	src, err := imageSourceFor(name, cfg)
	if err != nil {
		return err
	}

	// Stage 1 first — the rendered default file, or the user's `-f` file
	// byte-for-byte unmodified. Then the rendered preset stage when there is
	// one, then one file per preset install/verify script. Scripts are COPY'd
	// and run as files, never inlined into a RUN.
	staged := []stagedFile{{Name: "Dockerfile", Content: src.Stage1}}
	if src.TwoStage {
		staged = append(staged, stagedFile{Name: stageTwoDockerfileName, Content: src.Stage2})
	}
	staged = append(staged, presetScriptFiles(cfg.Presets)...)

	// Quoted, like everything ToScript interpolates and for the same reason:
	// these two run through `sh -lc` and the second is a `sudo rm -rf`. An
	// unquoted empty tag made the deferred cleanup `sudo rm -rf /tmp/`.
	if out, err := runShellExec(name, "sh", "-lc", "sudo mkdir -p "+quotedStagingDir+" && sudo chown $(id -u):$(id -g) "+quotedStagingDir); err != nil {
		return subprocess.WrapExitError("Failed to prepare build context in VM", out, err)
	}
	defer func() { _, _ = runShellExec(name, "sh", "-lc", "sudo rm -rf "+quotedStagingDir) }()

	for _, f := range staged {
		if err := stageBuildContextFile(name, stagingDir, f); err != nil {
			return err
		}
	}

	// build.log holds every build attempt of this invocation, truncated per
	// invocation rather than per build, so a two-stage failure keeps stage 1's
	// transcript alongside stage 2's.
	var buildLog bytes.Buffer
	flushBuildLog := func() {
		if f, logErr := openTruncLog(cfg.BuildLogPath()); logErr == nil {
			_, _ = f.Write(buildLog.Bytes())
			_ = f.Close()
		}
	}
	runBuild := func(args ...string) ([]byte, error) {
		out, err := runShellExec(name, args...)
		buildLog.Write(out)
		flushBuildLog()
		return out, err
	}

	// On the two-stage path stage 1 is the user's raw Dockerfile, built and
	// probed under <tag>-base before any preset work exists (D-14). Otherwise
	// this is the only build and it produces the final tag directly.
	stageOneTag := tag
	stageOneArgs := []string{"sudo", "nerdctl", "build", "-t", tag, "--build-arg", "RUN_USER=" + cfg.ContainerdUser, stagingDir}
	if src.TwoStage {
		stageOneTag = baseImageTagFor(name, cfg)
		// --build-arg RUN_USER stays: Phase 8's contract implies the user may
		// rely on it, and an unused build arg warns rather than fails.
		stageOneArgs = []string{"sudo", "nerdctl", "build", "-t", stageOneTag, "-f", stagingDir + "/Dockerfile", "--build-arg", "RUN_USER=" + cfg.ContainerdUser, stagingDir}
	}

	buildOut, buildErr := runBuild(stageOneArgs...)
	if buildErr != nil {
		return subprocess.WrapExitError(fmt.Sprintf("Failed to build bubble-agent image (see %s)", cfg.BuildLogPath()), buildOut, buildErr)
	}

	// Probe the run contract. The ordering guarantee is real only on the
	// two-stage `-f` path, where stageOneTag is the user's raw image built
	// WITHOUT any preset layer, so D-14 holds literally: no preset executes
	// against an image that cannot run the sandbox.
	//
	// On the default path stageOneTag == tag and stage 1 IS the fully rendered
	// Dockerfile — every `RUN sh -eu /tmp/NN-x.install.sh` and `.verify.sh`
	// emitted by userAndPresetLayers has already run by the time this probe
	// fires. Nothing is lost, because there the base is bubble's own image and
	// the contract is guaranteed by construction rather than by probe ordering;
	// but do not read this call as enforcing D-14 on that path.
	//
	// probeChecklistError already words itself from cfg.DockerfilePath.
	probeOut, probeErr := runShellExec(name, "sudo", "nerdctl", "run", "--rm", "--user", "root", stageOneTag, "sh", "-lc", fmt.Sprintf(runContractProbeScript, cfg.ContainerdUser))
	if probeErr != nil {
		failures := parseProbeFailures(probeOut)
		if len(failures) == 0 {
			return subprocess.WrapExitError("Failed to validate sandbox image run contract", probeOut, probeErr)
		}
		return probeChecklistError(cfg, failures)
	}

	if src.TwoStage {
		// ⚠ FA-02 (OPEN): this is the exact call whose `FROM <tag>-base` may
		// fail to resolve. See fa02Hint above and 19-01-SUMMARY.md § FA-02.
		// Stage 2 is not re-probed: stage 1 was, and stage 2 only adds preset
		// layers over it.
		stageTwoOut, stageTwoErr := runBuild("sudo", "nerdctl", "build", "-t", tag, "-f", stagingDir+"/"+stageTwoDockerfileName, stagingDir)
		if stageTwoErr != nil {
			return subprocess.WrapExitError(
				fmt.Sprintf("Failed to build preset layers over %s (see %s)%s", stageOneTag, cfg.BuildLogPath(), fa02Hint(stageOneTag, stageTwoOut)),
				stageTwoOut, stageTwoErr)
		}
	}

	uidOut, err := runShellExec(name, "sudo", "nerdctl", "run", "--rm", tag, "id", "-u", cfg.ContainerdUser)
	if err != nil {
		return subprocess.WrapExitError("Failed to discover sandbox user UID", uidOut, err)
	}
	gidOut, err := runShellExec(name, "sudo", "nerdctl", "run", "--rm", tag, "id", "-g", cfg.ContainerdUser)
	if err != nil {
		return subprocess.WrapExitError("Failed to discover sandbox user GID", gidOut, err)
	}

	uid := strings.TrimSpace(string(uidOut))
	gid := strings.TrimSpace(string(gidOut))
	if err := os.MkdirAll(filepath.Dir(cfg.RunUserIDsCachePath()), 0o755); err != nil {
		return fmt.Errorf("bubble: error: could not write sandbox user UID/GID cache: %w", err)
	}
	if err := os.WriteFile(cfg.RunUserIDsCachePath(), []byte(uid+":"+gid+"\n"), 0o644); err != nil {
		return fmt.Errorf("bubble: error: could not write sandbox user UID/GID cache: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755); err != nil {
		return fmt.Errorf("bubble: error: could not write image-built marker: %w", err)
	}
	if err := os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(renderMarker(src, cfg)), 0o644); err != nil {
		return fmt.Errorf("bubble: error: could not write image-built marker: %w", err)
	}

	return nil
}

// Marker line indices. Readers take line 1 via SplitN(data, "\n", 2)[0], so
// the format stays backward-compatible for readers — but every writer must
// write all four lines or the readout silently reports a missing selection.
const (
	markerLineHash = iota
	markerLineTimestamp
	markerLineSelection
	markerLineDockerfile
	markerLineCount
)

// renderMarker is the four-line image-built marker: hash, RFC3339 build
// timestamp, the preset selection this image was built from (D-07), and the
// resolved custom Dockerfile path.
//
// An empty selection writes an EMPTY line 3, not the literal word "none", so
// presence and absence stay machine-distinguishable; `bubble status` maps empty
// to "none" at display time only. Line 4 is empty when there is no `-f`.
func renderMarker(src imageSource, cfg config.Config) string {
	lines := make([]string, markerLineCount)
	lines[markerLineHash] = src.Hash(cfg)
	lines[markerLineTimestamp] = time.Now().UTC().Format(time.RFC3339)
	lines[markerLineSelection] = selectionDisplay(cfg.Presets)
	lines[markerLineDockerfile] = cfg.DockerfilePath
	return strings.Join(lines, "\n") + "\n"
}

// markerLine returns the given 0-based marker line, or "" when the marker has
// fewer lines than that — which is how a legacy two-line marker degrades to an
// empty selection and an empty Dockerfile path.
func markerLine(data []byte, i int) string {
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if i >= len(lines) {
		return ""
	}
	return strings.TrimRight(lines[i], "\r")
}

// parseSelectionLine splits marker line 3 back into source references. Tokens
// can never contain a comma — the `--preset` preflight rejects one outright
// (D-31) precisely so this round trip is unambiguous.
//
// An empty line yields an empty slice, never a one-element slice holding the
// empty string; "no selection" and "one preset named nothing" must not collide.
func parseSelectionLine(line string) []string {
	var refs []string
	for _, tok := range strings.Split(line, ",") {
		if tok = strings.TrimSpace(tok); tok != "" {
			refs = append(refs, tok)
		}
	}
	return refs
}

// hydrateFromMarker rebuilds the selection and custom-Dockerfile path that the
// current image was actually built from, by reading marker lines 3 and 4.
//
// This is the read-only observer's half of the currency check (RESEARCH
// Pitfall 2). `bubble status` constructs its cfg from newConfig(name) alone —
// it has no `--preset` flag and never sets DockerfilePath — so recomputing the
// expected hash from that cfg compares a preset-built (or `-f`-built) image
// against an empty, Dockerfile-less selection and reports `Marker current: no`
// forever. Hydration feeds the recomputation the selection the image was built
// from, which is by construction the honest answer: the selection is not
// persisted anywhere else (D-09).
//
// A boolean "presets were specified" flag on Config is deliberately NOT used
// instead: it cannot distinguish "the caller chose an empty selection" from
// "the caller is an observer", and a bare `bubble shell` genuinely chooses an
// empty selection (D-10).
//
// Failure degrades to stale, never to an error. A legacy two-line marker
// hydrates to an empty selection and an empty Dockerfile path, and its v2 hash
// can never equal a v3 hash — the intended one-time global rebuild. A line-3
// token naming a user preset file that has since been deleted or edited is
// dropped, so the recomputed hash differs and the image reports stale, which is
// exactly right: that image no longer matches its sources.
func hydrateFromMarker(cfg config.Config) config.Config {
	data, err := os.ReadFile(cfg.ImageBuiltMarkerPath())
	if err != nil {
		return cfg
	}

	var presets []preset.Preset
	for _, ref := range parseSelectionLine(markerLine(data, markerLineSelection)) {
		var (
			p       preset.Preset
			loadErr error
		)
		if preset.IsPathForm(ref) {
			p, loadErr = preset.LoadFile(ref)
		} else {
			p, loadErr = preset.LoadBuiltin(ref)
		}
		if loadErr != nil {
			continue
		}
		presets = append(presets, p)
	}
	cfg.Presets = presets
	cfg.DockerfilePath = markerLine(data, markerLineDockerfile)
	return cfg
}

// imageMarkerIsCurrent recomputes the expected hash from cfg VERBATIM and
// compares it to the marker's stored hash. It does not hydrate: this is the
// authority on the launch path, and recomputing from what the caller actually
// asked for is exactly what makes a preset-less `bubble shell` after a preset
// build find the marker stale and rebuild to a bare image (D-10).
//
// The read-only observer path hydrates instead — see ImageMarkerIsCurrent in
// status.go.
func imageMarkerIsCurrent(vmName string, cfg config.Config) (bool, error) {
	data, err := os.ReadFile(cfg.ImageBuiltMarkerPath())
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}

	src, err := imageSourceFor(vmName, cfg)
	if err != nil {
		return false, err
	}

	return markerLine(data, markerLineHash) == src.Hash(cfg), nil
}

func readRunUserIDs(cfg config.Config) (uid, gid string, err error) {
	data, err := os.ReadFile(cfg.RunUserIDsCachePath())
	if err != nil {
		return "", "", fmt.Errorf("bubble: error: could not read cached sandbox user UID/GID: %w", err)
	}

	trimmed := strings.TrimSpace(string(data))
	parts := strings.Split(trimmed, ":")
	if len(parts) != 2 || !isDigitsOnly(parts[0]) || !isDigitsOnly(parts[1]) {
		return "", "", fmt.Errorf("bubble: error: malformed cached sandbox user UID/GID %q", trimmed)
	}

	return parts[0], parts[1], nil
}

func isDigitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
