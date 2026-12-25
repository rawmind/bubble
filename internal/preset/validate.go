package preset

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
var pathCharsetRe = regexp.MustCompile(`^[_A-Za-z0-9._/-]+$`)
var sandboxNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

func ValidateRunUser(runUser string) error {
	if !nameRe.MatchString(runUser) {
		return fmt.Errorf("bubble: error: run user %q is not a valid identifier; refusing to use it as the credential-path root", runUser)
	}
	return nil
}

func ValidateSandboxName(name string) error {
	if !sandboxNameRe.MatchString(name) {
		return fmt.Errorf("bubble: error: sandbox name %q is not a valid identifier; refusing to use it as a credential-namespace segment", name)
	}
	return nil
}

func Validate(p Preset, runUser string) error {
	var offenders []string
	if runUser != "" {
		if err := ValidateRunUser(runUser); err != nil {
			offenders = append(offenders, fmt.Sprintf("run user %q is not a valid identifier", runUser))
		}
	}

	switch {
	case strings.TrimSpace(p.Name) == "":
		offenders = append(offenders, "name: is missing — every preset must declare a name")
	case !nameRe.MatchString(p.Name):
		offenders = append(offenders, fmt.Sprintf("name %q is not a valid preset identifier (want %s)", p.Name, nameRe.String()))
	}

	if strings.TrimSpace(p.Install) == "" && len(p.Mounts) == 0 {
		offenders = append(offenders, "declares neither install: nor mounts: — a preset must ask the sandbox for at least one of them")
	}

	for i, m := range p.Mounts {
		where := fmt.Sprintf("mounts[%d]", i)

		switch strings.TrimSpace(m.Kind) {
		case "dir":
			if m.Init != "" {
				offenders = append(offenders, fmt.Sprintf("%s: init: is only meaningful for kind: file", where))
			}
		case "file":
			// init: "" is legal here and seeds a zero-byte file
		case "":
			offenders = append(offenders, fmt.Sprintf("%s: kind: is missing (want dir or file)", where))
		default:
			offenders = append(offenders, fmt.Sprintf("%s: kind %q is not dir or file", where, m.Kind))
		}

		offenders = append(offenders, modeOffenders(where, m.Mode)...)
		offenders = append(offenders, pathOffenders(where+" path", m.Path)...)
	}

	offenders = append(offenders, copyOffenders(p)...)

	for i, entry := range p.Path {
		offenders = append(offenders, pathOffenders(fmt.Sprintf("path[%d]", i), entry)...)
	}

	if len(offenders) == 0 {
		return nil
	}

	ref := p.SourceRef()
	if ref == "" {
		ref = p.Name
	}
	var b strings.Builder
	fmt.Fprintf(&b, "bubble: error: preset %q is not valid. Fix these before retrying:\n", ref)
	for _, line := range offenders {
		fmt.Fprintf(&b, "  • %s\n", line)
	}
	b.WriteString("→ fix the preset and retry")
	return fmt.Errorf("%s", b.String())
}

func modeOffenders(where, mode string) []string {
	_, err := parseMountMode(mode)
	return explainModeOffenders(where, mode, err)
}

func explainModeOffenders(where, mode string, err error) []string {
	switch {
	case errors.Is(err, errModeMissing):
		return []string{fmt.Sprintf("%s: mode: is missing (quote it, e.g. mode: \"0700\")", where)}
	case errors.Is(err, errModeNotOctal):
		return []string{fmt.Sprintf("%s: mode %q is not an octal file mode (e.g. \"0700\")", where, mode)}
	case errors.Is(err, errModeTooHigh):
		return []string{fmt.Sprintf("%s: mode %q is above 0777 and is not a file permission", where, mode)}
	case err != nil:
		return []string{fmt.Sprintf("%s: mode %q is not usable: %v", where, mode, err)}
	}
	return nil
}

func pathOffenders(what, value string) []string {
	if value == "" {
		return []string{fmt.Sprintf("%s is empty", what)}
	}

	if !pathCharsetRe.MatchString(value) {
		return []string{fmt.Sprintf("%s %q contains a byte outside the allowed set [A-Za-z0-9._/-] (plus _); preset paths are plain ASCII", what, value)}
	}

	var out []string
	if strings.HasPrefix(value, "/") {
		out = append(out, fmt.Sprintf("%s %q is absolute; preset paths are relative to the run user's home and can never name a host path", what, value))
	}
	for _, seg := range strings.Split(value, "/") {
		if seg == ".." {
			out = append(out, fmt.Sprintf("%s %q contains a %q segment and would escape the run user's home", what, value, ".."))
			break
		}
	}
	if len(out) == 0 {
		switch cleaned := path.Clean(value); {
		case cleaned == "", cleaned == ".", cleaned == "..",
			strings.HasPrefix(cleaned, "/"), strings.HasPrefix(cleaned, "../"):
			out = append(out, fmt.Sprintf("%s %q does not name anything inside the run user's home", what, value))
		}
	}
	return out
}

func HoistPaths(presets []Preset) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range presets {
		for _, entry := range p.Path {
			e := strings.TrimSpace(entry)
			if e == "" || seen[e] {
				continue
			}
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}
