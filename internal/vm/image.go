package vm

import (
	"bufio"
	"bytes"
	"errors"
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

const maxDockerfileLine = 1 << 20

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

const buildContextFileMode = 0o644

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

const stageTwoDockerfileName = "Dockerfile.presets"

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

var runInImage = func(vmName, tag string, args ...string) (stdout, stderr []byte, err error) {
	return runShellOutput(vmName, append([]string{"sudo", "nerdctl", "run", "--rm", tag}, args...)...)
}

func sandboxUserID(vmName, tag, flag, kind, user string) (string, error) {
	stdout, stderr, err := runInImage(vmName, tag, "id", flag, user)
	if err != nil {
		return "", subprocess.WrapExitError("Failed to discover sandbox user "+kind, append(stdout, stderr...), err)
	}
	id := strings.TrimSpace(string(stdout))
	if !isDigitsOnly(id) {
		return "", fmt.Errorf("bubble: error: could not read the sandbox user %s from the new image, got %q (messages: %q); run the command again", kind, id, strings.TrimSpace(string(stderr)))
	}
	return id, nil
}

func buildImage(name string, cfg config.Config) error {
	if cfg.IsShared(name) {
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
	staged := []stagedFile{{Name: "Dockerfile", Content: src.Stage1}}
	if src.TwoStage {
		staged = append(staged, stagedFile{Name: stageTwoDockerfileName, Content: src.Stage2})
	}
	staged = append(staged, presetScriptFiles(cfg.Presets)...)
	if err := stopLeftoverBuild(name, stagingDir); err != nil {
		return err
	}
	if err := markBuildUnfinished(cfg); err != nil {
		return err
	}
	if out, err := runShellExec(name, "sh", "-lc", "sudo mkdir -p "+quotedStagingDir+" && sudo chown $(id -u):$(id -g) "+quotedStagingDir); err != nil {
		return subprocess.WrapExitError("Failed to prepare build context in VM", out, err)
	}
	defer func() { _, _ = runShellExec(name, "sh", "-lc", "sudo rm -rf "+quotedStagingDir) }()

	for _, f := range staged {
		if err := stageBuildContextFile(name, stagingDir, f); err != nil {
			return err
		}
	}

	var buildLog bytes.Buffer
	flushBuildLog := func() {
		if f, logErr := openTruncLog(cfg.BuildLogPath()); logErr == nil {
			_, _ = f.Write(buildLog.Bytes())
			_ = f.Close()
		}
	}
	runBuild := func(args ...string) ([]byte, error) {
		out, err := runBuildCommand(name, args...)
		buildLog.Write(out)
		flushBuildLog()
		return out, err
	}

	stageOneTag := tag
	stageOneArgs := []string{"sudo", "nerdctl", "build", "-t", tag, "--build-arg", "RUN_USER=" + cfg.ContainerdUser, stagingDir}
	if src.TwoStage {
		stageOneTag = baseImageTagFor(name, cfg)
		stageOneArgs = []string{"sudo", "nerdctl", "build", "-t", stageOneTag, "-f", stagingDir + "/Dockerfile", "--build-arg", "RUN_USER=" + cfg.ContainerdUser, stagingDir}
	}

	buildOut, buildErr := runBuild(stageOneArgs...)
	if buildErr != nil {
		return subprocess.WrapExitError(fmt.Sprintf("Failed to build bubble-agent image (see %s)", cfg.BuildLogPath()), buildOut, buildErr)
	}

	probeOut, probeErr := runShellExec(name, "sudo", "nerdctl", "run", "--rm", "--user", "root", stageOneTag, "sh", "-lc", fmt.Sprintf(runContractProbeScript, cfg.ContainerdUser))
	if probeErr != nil {
		failures := parseProbeFailures(probeOut)
		if len(failures) == 0 {
			return subprocess.WrapExitError("Failed to validate sandbox image run contract", probeOut, probeErr)
		}
		return probeChecklistError(cfg, failures)
	}

	if src.TwoStage {
		stageTwoOut, stageTwoErr := runBuild("sudo", "nerdctl", "build", "-t", tag, "-f", stagingDir+"/"+stageTwoDockerfileName, stagingDir)
		if stageTwoErr != nil {
			return subprocess.WrapExitError(
				fmt.Sprintf("Failed to build preset layers over %s (see %s)%s", stageOneTag, cfg.BuildLogPath(), fa02Hint(stageOneTag, stageTwoOut)),
				stageTwoOut, stageTwoErr)
		}
	}

	uid, err := sandboxUserID(name, tag, "-u", "UID", cfg.ContainerdUser)
	if err != nil {
		return err
	}
	gid, err := sandboxUserID(name, tag, "-g", "GID", cfg.ContainerdUser)
	if err != nil {
		return err
	}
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

	return markBuildFinished(cfg)
}

const (
	markerLineHash = iota
	markerLineTimestamp
	markerLineSelection
	markerLineDockerfile
	markerLineCount
)

func renderMarker(src imageSource, cfg config.Config) string {
	lines := make([]string, markerLineCount)
	lines[markerLineHash] = src.Hash(cfg)
	lines[markerLineTimestamp] = time.Now().UTC().Format(time.RFC3339)
	lines[markerLineSelection] = selectionDisplay(cfg.Presets)
	lines[markerLineDockerfile] = cfg.DockerfilePath
	return strings.Join(lines, "\n") + "\n"
}

func markerLine(data []byte, i int) string {
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if i >= len(lines) {
		return ""
	}
	return strings.TrimRight(lines[i], "\r")
}

func parseSelectionLine(line string) []string {
	var refs []string
	for _, tok := range strings.Split(line, ",") {
		if tok = strings.TrimSpace(tok); tok != "" {
			refs = append(refs, tok)
		}
	}
	return refs
}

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

func imageMarkerIsCurrent(vmName string, cfg config.Config) (bool, error) {
	if unfinished, err := buildUnfinished(cfg); err != nil || unfinished {
		return false, err
	}

	data, err := os.ReadFile(cfg.ImageBuiltMarkerPath())
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}

	if _, _, err := readRunUserIDs(cfg); errors.Is(err, errMalformedUserIDs) {
		return false, nil
	}

	src, err := imageSourceFor(vmName, cfg)
	if err != nil {
		return false, err
	}

	return markerLine(data, markerLineHash) == src.Hash(cfg), nil
}

var errMalformedUserIDs = errors.New("malformed cached sandbox user UID/GID")

func readRunUserIDs(cfg config.Config) (uid, gid string, err error) {
	data, err := os.ReadFile(cfg.RunUserIDsCachePath())
	if err != nil {
		return "", "", fmt.Errorf("bubble: error: could not read cached sandbox user UID/GID: %w", err)
	}

	trimmed := strings.TrimSpace(string(data))
	parts := strings.Split(trimmed, ":")
	if len(parts) != 2 || !isDigitsOnly(parts[0]) || !isDigitsOnly(parts[1]) {
		return "", "", fmt.Errorf("bubble: error: %w %q; run `bubble shell` to rebuild the image", errMalformedUserIDs, trimmed)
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
