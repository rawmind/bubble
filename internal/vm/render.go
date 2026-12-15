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

type stagedFile struct {
	Name    string
	Content []byte
}

type renderOptions struct {
	FromRef           string
	RunUser           string
	Presets           []preset.Preset
	IncludeBaseLayers bool
}

type renderTemplateData struct {
	Layers string
}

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

func hoistedPathEntries(presets []preset.Preset, runUser string) []string {
	home := "/home/" + runUser
	entries := preset.HoistPaths(presets)
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, home+"/"+e)
	}
	return out
}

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
	if entries := hoistedPathEntries(presets, runUser); len(entries) > 0 {
		b.WriteString("USER root\n")
		fmt.Fprintf(&b, "RUN printf '%%s\\n' 'export PATH=\"%s:$PATH\"' > %s\n", strings.Join(entries, ":"), presetPathProfile)
		fmt.Fprintf(&b, "USER %s\n", runUser)
	}
	return b.String()
}

const presetPathProfile = "/etc/profile.d/bubble-preset-path.sh"

func renderDockerfile(cfg config.Config, opts renderOptions) ([]byte, error) {
	runUser := opts.RunUser
	if runUser == "" {
		runUser = cfg.ContainerdUser
	}

	if runUser == "" {
		return nil, fmt.Errorf("bubble: error: cannot render sandbox Dockerfile without a run user")
	}

	if err := preset.ValidateRunUser(runUser); err != nil {
		return nil, err
	}

	if err := rejectDockerfileUnsafe(opts.Presets); err != nil {
		return nil, err
	}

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

func selectionRefs(presets []preset.Preset) []string {
	refs := make([]string, 0, len(presets))
	for _, p := range presets {
		refs = append(refs, p.SourceRef())
	}
	return refs
}

func selectionDisplay(presets []preset.Preset) string {
	return strings.Join(selectionRefs(presets), ", ")
}
