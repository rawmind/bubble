package vm

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"text/template"

	"bubble/internal/config"
	"bubble/internal/preset"
)

// stagedFile is one artifact copied into the VM's build context.
type stagedFile struct {
	Name    string
	Content []byte
}

// renderOptions controls Dockerfile rendering.
//
// IncludeBaseLayers true renders the full default image from the embedded
// template. False is stage 2 of the two-stage `-f` build (D-14): FROM the
// user's already-built and already-probed stage-1 image, presets layered on
// top, and nothing of bubble's own base image re-emitted.
type renderOptions struct {
	FromRef           string
	RunUser           string
	Presets           []preset.Preset
	IncludeBaseLayers bool
}

type renderTemplateData struct {
	Layers string
}

// presetScriptFiles returns the install/verify scripts to stage in the build
// context, one file per preset per non-empty script. Names are index-prefixed
// so selection order survives on disk and two presets cannot collide.
func presetScriptFiles(presets []preset.Preset) []stagedFile {
	var files []stagedFile
	for i, p := range presets {
		if body := strings.TrimSpace(p.Install); body != "" {
			files = append(files, stagedFile{Name: scriptFileName(i, p.Name, "install"), Content: scriptBody(p.Install)})
		}
		if body := strings.TrimSpace(p.Verify); body != "" {
			files = append(files, stagedFile{Name: scriptFileName(i, p.Name, "verify"), Content: scriptBody(p.Verify)})
		}
	}
	return files
}

func scriptFileName(index int, presetName, kind string) string {
	return fmt.Sprintf("%02d-%s.%s.sh", index, presetName, kind)
}

func scriptBody(s string) []byte {
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return []byte(s)
}

// hoistedPathEntries prefixes each hoisted PATH entry with the run user's home,
// because preset paths are home-relative (D-33). The ordering and dedup rule
// itself lives in preset.HoistPaths so it has exactly one implementation and
// one test (D-02/D-11).
func hoistedPathEntries(presets []preset.Preset, runUser string) []string {
	home := "/home/" + runUser
	entries := preset.HoistPaths(presets)
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, home+"/"+e)
	}
	return out
}

// rejectDockerfileUnsafe refuses any preset value destined for a Dockerfile
// instruction position that could break out of its line (T-19-02). Script
// bodies are exempt: they are COPY'd as files and never reach an instruction.
func rejectDockerfileUnsafe(presets []preset.Preset) error {
	check := func(what, value string) error {
		if strings.ContainsAny(value, "\n\r") {
			return fmt.Errorf("bubble: error: preset %s %q must not contain a newline", what, value)
		}
		return nil
	}
	for _, p := range presets {
		if err := check("name", p.Name); err != nil {
			return err
		}
		for _, entry := range p.Path {
			if err := check("path entry", entry); err != nil {
				return err
			}
		}
		for _, m := range p.Mounts {
			if err := check("mount path", m.Path); err != nil {
				return err
			}
		}
	}
	return nil
}

// userAndPresetLayers is the single place that decides where `USER <run-user>`
// goes relative to the preset layers (D-15), and it serves BOTH render
// branches: the default path interpolates it into the embedded template, and
// stage 2 emits it directly after its FROM. Two emitters is precisely where
// D-15 gets forgotten on one of them — stage 1 may end on any user, commonly
// root, and a preset install inheriting that would write root-owned artifacts
// into the run user's home (T-19-04).
//
// Order: USER first, then the hoisted ENV PATH, then one COPY+RUN install pair
// per preset in selection order, then one COPY+RUN verify pair per preset in
// the same order.
func userAndPresetLayers(presets []preset.Preset, runUser string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "USER %s\n", runUser)
	if entries := hoistedPathEntries(presets, runUser); len(entries) > 0 {
		fmt.Fprintf(&b, "ENV PATH=\"%s:$PATH\"\n", strings.Join(entries, ":"))
	}
	for i, p := range presets {
		if strings.TrimSpace(p.Install) != "" {
			name := scriptFileName(i, p.Name, "install")
			fmt.Fprintf(&b, "COPY %s /tmp/%s\n", name, name)
			fmt.Fprintf(&b, "RUN sh -eu /tmp/%s\n", name)
		}
	}
	for i, p := range presets {
		if strings.TrimSpace(p.Verify) != "" {
			name := scriptFileName(i, p.Name, "verify")
			fmt.Fprintf(&b, "COPY %s /tmp/%s\n", name, name)
			fmt.Fprintf(&b, "RUN sh -eu /tmp/%s\n", name)
		}
	}
	return b.String()
}

func renderDockerfile(cfg config.Config, opts renderOptions) ([]byte, error) {
	runUser := opts.RunUser
	if runUser == "" {
		runUser = cfg.ContainerdUser
	}
	if runUser == "" {
		return nil, fmt.Errorf("bubble: error: cannot render sandbox Dockerfile without a run user")
	}
	// rejectDockerfileUnsafe below covers every preset-authored value that lands
	// in an instruction position — but not this one, which reaches four of them:
	// `USER %s`, the hoisted `ENV PATH="/home/<runUser>/...:$PATH"`, and stage
	// two's `ENV BUBBLE_DIR="/home/%s/bubble"`. It is also the "/home/<run-user>"
	// containment root, which MountSetFor validates at the other site the same
	// prefix is applied (mount.go). Both properties are asserted here so a future
	// --run-user flag cannot introduce a Dockerfile injection and a containment
	// widening in one commit; ContainerdUser is a compile-time constant today.
	if err := preset.ValidateRunUser(runUser); err != nil {
		return nil, err
	}

	// rejectDockerfileUnsafe stays first so its precise "must not contain a
	// newline" wording is what a preset author sees for the instruction-position
	// case it was written for.
	if err := rejectDockerfileUnsafe(opts.Presets); err != nil {
		return nil, err
	}
	// preset.New is an exported constructor that never touches the validator,
	// so "validated at load time" is a property of the loaders, not of the
	// Preset type. Without this sweep a Path entry containing `"` reaches
	// `ENV PATH="%s:$PATH"` unescaped, because the only other check here is for
	// \n and \r. The run user is passed for real, not "": this is one of the two
	// sites where the "/home/<run-user>/" prefix is actually applied.
	for _, p := range opts.Presets {
		if err := preset.Validate(p, runUser); err != nil {
			return nil, err
		}
	}

	if !opts.IncludeBaseLayers {
		return renderStageTwo(opts, runUser)
	}

	tmpl, err := template.New("Dockerfile").Parse(string(bubbleAgentDockerfile))
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not parse the embedded Dockerfile template: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, renderTemplateData{
		Layers: userAndPresetLayers(opts.Presets, runUser),
	}); err != nil {
		return nil, fmt.Errorf("bubble: error: could not render the sandbox Dockerfile: %w", err)
	}
	return buf.Bytes(), nil
}

// renderStageTwo is the two-stage `-f` shape (D-14): preset layers over the
// user's already-built, already-probed stage-1 image.
//
// It deliberately re-emits none of bubble's base image: no package installs,
// no run-user creation, no git config. Those belong to bubble's own base layers
// on the default path and to the user's stage 1 here (T-19-15); silently
// re-running them over someone else's image would be exactly the "raw build, no
// injected contract" violation Phase 8 forbids.
//
// ⚠ FA-02 (OPEN, unverified): the `FROM` this emits names a tag built by
// stage 1 moments earlier in the same VM. Whether BuildKit in bubble's Lima VM
// resolves such a local tag is the phase's front-loaded unknown and is NOT
// settled — see 19-01-SUMMARY.md § FA-02. If it does not resolve, the failure
// surfaces at the stage-2 `nerdctl build` in image.go, not here; buildStageTwo
// there names the diagnostic strings and the three fallbacks.
func renderStageTwo(opts renderOptions, runUser string) ([]byte, error) {
	fromRef := strings.TrimSpace(opts.FromRef)
	if fromRef == "" {
		return nil, fmt.Errorf("bubble: error: cannot render preset layers without a base image reference")
	}
	if strings.ContainsAny(opts.FromRef, "\n\r") {
		return nil, fmt.Errorf("bubble: error: base image reference %q must not contain a newline", opts.FromRef)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "FROM %s\n", fromRef)
	b.WriteString(userAndPresetLayers(opts.Presets, runUser))
	fmt.Fprintf(&b, "ENV BUBBLE_DIR=\"/home/%s/bubble\"\n", runUser)
	b.WriteString("WORKDIR $BUBBLE_DIR\n")
	return []byte(b.String()), nil
}

// selectionDescriptor is the hash input covering the selection: each preset's
// source reference plus a digest of its exact source bytes, in selection order.
// It is what makes a preset-only change move imageSourceHash (D-16), including
// changes to install/verify scripts whose bytes never appear in the rendered
// Dockerfile.
func selectionDescriptor(presets []preset.Preset) []byte {
	var buf bytes.Buffer
	for _, p := range presets {
		buf.WriteString(p.SourceRef())
		buf.WriteByte(0)
		sum := sha256.Sum256(p.SourceBytes())
		buf.WriteString(hex.EncodeToString(sum[:]))
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

// selectionRefs is the selection's source references in selection order. It is
// the shared half of selectionDisplay (which renders the marker's line 3) and
// rebuildNotice (which compares an incoming selection against the marker's).
func selectionRefs(presets []preset.Preset) []string {
	refs := make([]string, 0, len(presets))
	for _, p := range presets {
		refs = append(refs, p.SourceRef())
	}
	return refs
}

// selectionDisplay is the marker's line-3 rendering of the selection: source
// references joined with ", " in selection order, empty for no selection.
func selectionDisplay(presets []preset.Preset) string {
	return strings.Join(selectionRefs(presets), ", ")
}
