package vm

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

var composePrecedence = []string{"compose.yaml", "compose.yml", "docker-compose.yml"}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func resolveComposeFile(cwd, explicit string) (string, error) {
	if explicit != "" {
		p := explicit
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		if !withinDir(cwd, p) {
			return "", fmt.Errorf("bubble: error: compose file %q must live inside the project directory — only files under %s are synced into the sandbox", explicit, cwd)
		}
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			return "", fmt.Errorf("bubble: error: compose file %q not found", explicit)
		}
		return p, nil
	}

	if fileExists(filepath.Join(cwd, "compose.yaml")) && fileExists(filepath.Join(cwd, "compose.yml")) {
		return "", fmt.Errorf("bubble: error: both compose.yaml and compose.yml are present — remove one or pass -f to pick the compose file explicitly")
	}

	for _, name := range composePrecedence {
		if p := filepath.Join(cwd, name); fileExists(p) {
			return p, nil
		}
	}
	return "", fmt.Errorf("bubble: error: no compose file found (looked for compose.yaml, compose.yml, docker-compose.yml) — run bubble compose up from a project with one, or pass -f")
}

func ResolveComposeFile(cwd, explicit string) (string, error) {
	return resolveComposeFile(cwd, explicit)
}

type composeDoc struct {
	Services map[string]composeService `yaml:"services"`
	Volumes  map[string]yaml.Node      `yaml:"volumes"`
}

type composeService struct {
	Build   yaml.Node   `yaml:"build"`
	Volumes []yaml.Node `yaml:"volumes"`
	EnvFile yaml.Node   `yaml:"env_file"`
}

func withinDir(base, target string) bool {
	base = filepath.Clean(base)
	target = filepath.Clean(target)
	return target == base || strings.HasPrefix(target, base+string(os.PathSeparator))
}

func classifyBindSource(cwd, src string) (bool, string) {
	if strings.HasPrefix(src, "/") {
		return true, src + " → absolute path is not inside the synced workspace"
	}
	if strings.HasPrefix(src, "~") {
		return true, src + " → home-relative path is not inside the synced workspace"
	}
	if strings.HasPrefix(src, ".") {
		abs := filepath.Clean(filepath.Join(cwd, src))
		if !withinDir(cwd, abs) {
			return true, src + " → escapes the project directory"
		}
		if _, err := os.Stat(abs); err != nil {
			return true, src + " → not in synced workspace"
		}
		return false, ""
	}
	return false, ""
}

func classifyVolumeNode(node yaml.Node, cwd string) (bool, string) {
	switch node.Kind {
	case yaml.ScalarNode:
		sep := strings.Index(node.Value, ":")
		if sep < 0 {
			return false, ""
		}
		return classifyBindSource(cwd, node.Value[:sep])
	case yaml.MappingNode:
		var m struct {
			Type   string `yaml:"type"`
			Source string `yaml:"source"`
		}
		if err := node.Decode(&m); err != nil {
			return false, ""
		}
		if m.Type == "volume" || m.Source == "" {
			return false, ""
		}
		return classifyBindSource(cwd, m.Source)
	}
	return false, ""
}

func envFileEntries(node yaml.Node) []string {
	switch node.Kind {
	case yaml.ScalarNode:
		return []string{node.Value}
	case yaml.SequenceNode:
		var entries []string
		for _, item := range node.Content {
			switch item.Kind {
			case yaml.ScalarNode:
				entries = append(entries, item.Value)
			case yaml.MappingNode:
				var m struct {
					Path string `yaml:"path"`
				}
				if err := item.Decode(&m); err == nil && m.Path != "" {
					entries = append(entries, m.Path)
				} else {
					entries = append(entries, "unrecognized env_file entry")
				}
			}
		}
		return entries
	}
	return nil
}

func classifyEnvFile(cwd, entry string) (bool, string) {
	if strings.HasPrefix(entry, "~") {
		return true, entry + " → home-relative path is not inside the synced workspace"
	}
	abs := entry
	if !filepath.IsAbs(abs) {
		abs = filepath.Clean(filepath.Join(cwd, entry))
	} else {
		return true, entry + " → absolute path is not inside the synced workspace"
	}
	if !withinDir(cwd, abs) {
		return true, entry + " → escapes the project directory"
	}
	if _, err := os.Stat(abs); err != nil {
		return true, entry + " → not found"
	}
	return false, ""
}

func runComposePreflight(cwd, composeFilePath string) error {
	data, err := os.ReadFile(composeFilePath)
	if err != nil {
		return fmt.Errorf("bubble: error: could not read compose file %q: %w", composeFilePath, err)
	}

	var doc composeDoc
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("bubble: error: could not parse compose file %q: %w", composeFilePath, err)
	}

	names := make([]string, 0, len(doc.Services))
	for name := range doc.Services {
		names = append(names, name)
	}
	sort.Strings(names)

	var offenders []string
	for _, name := range names {
		svc := doc.Services[name]
		if svc.Build.Kind != 0 {
			offenders = append(offenders, fmt.Sprintf("service %q uses build: (unsupported — image-based services only)", name))
		}
		for _, vol := range svc.Volumes {
			if offends, detail := classifyVolumeNode(vol, cwd); offends {
				offenders = append(offenders, fmt.Sprintf("service %q volumes %s", name, detail))
			}
		}
		for _, entry := range envFileEntries(svc.EnvFile) {
			if offends, detail := classifyEnvFile(cwd, entry); offends {
				offenders = append(offenders, fmt.Sprintf("service %q env_file %s", name, detail))
			}
		}
	}

	if len(offenders) == 0 {
		return nil
	}

	var b strings.Builder
	b.WriteString("bubble: error: this compose file cannot run in the sandbox. Fix these before retrying:\n")
	for _, line := range offenders {
		fmt.Fprintf(&b, "  • %s\n", line)
	}
	b.WriteString("  (prefer named volumes over relative bind mounts — relative binds are VM-ephemeral)\n")
	b.WriteString("→ fix compose file and retry")
	return fmt.Errorf("%s", b.String())
}

func RunComposePreflight(cwd, composeFilePath string) error {
	return runComposePreflight(cwd, composeFilePath)
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func countStarted(out []byte) int {
	seen := make(map[string]struct{})
	for _, line := range strings.Split(string(out), "\n") {
		lower := strings.ToLower(line)
		if !strings.Contains(lower, "container") || strings.Contains(lower, "network") || strings.Contains(lower, "volume") {
			continue
		}
		if !containsAny(line, "Creating", "Created", "Starting", "Started", "Running") {
			continue
		}
		fields := strings.Fields(line)
		for i, f := range fields {
			if strings.EqualFold(f, "container") && i+1 < len(fields) {
				seen[fields[i+1]] = struct{}{}
				break
			}
		}
	}
	return len(seen)
}

func composeVMPaths(vmName string, cfg config.Config, vmRelComposeFile string) (proj, vmWorkspace, vmFile string, err error) {
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return "", "", "", err
	}
	vmWorkspace = guestHome + "/" + workspaceRelPathFor(vmName, cfg)
	vmFile = vmWorkspace + "/" + vmRelComposeFile
	proj = composeProjectNameFor(cfg.Name)
	return proj, vmWorkspace, vmFile, nil
}

func isStaleBridgeError(msg string) bool {
	return strings.Contains(msg, "already has an ip address different from")
}

func classifyComposeExit(context string, err error) error {
	if err == nil {
		return nil
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() && ws.Signal() == syscall.SIGINT {
			return nil
		}
		return &subprocess.SilentExitError{Code: exitErr.ExitCode()}
	}
	return subprocess.WrapExitError(context, nil, err)
}

func ComposeUp(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, noSync bool) error {
	if err := ensureShellImage(vmName, cfg); err != nil {
		return err
	}

	if !noSync {
		if err := SyncWorkspace(vmName, cfg, projectDir); err != nil {
			return err
		}
	}

	netName := networkNameFor(cfg.Name)
	if err := EnsureNetwork(vmName, cfg, netName); err != nil {
		if isStaleBridgeError(strings.ToLower(err.Error())) {
			return fmt.Errorf("bubble: error: the project network could not be recreated after a previous down left a stale bridge — run 'bubble destroy' to clear it, then retry")
		}
		return err
	}

	proj, vmWorkspace, vmFile, err := composeVMPaths(vmName, cfg, vmRelComposeFile)
	if err != nil {
		return err
	}

	out, cerr := runShellExec(vmName, "sudo", "nerdctl", "compose",
		"-p", proj, "-f", vmFile, "--project-directory", vmWorkspace, "up", "-d")
	if lf, lerr := openTruncLog(cfg.ComposeLogPath()); lerr == nil {
		_, _ = lf.Write(out)
		_ = lf.Close()
	}
	if cerr != nil {
		return subprocess.WrapExitError(fmt.Sprintf("Failed to bring compose stack up (see %s)", cfg.ComposeLogPath()), out, cerr)
	}

	fmt.Fprintf(os.Stdout, "→ network %s ready\n", netName)
	fmt.Fprintf(os.Stdout, "✓ started %d services (see %s)\n", countStarted(out), cfg.ComposeLogPath())
	return nil
}

func ComposeDown(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, dropVolumes bool) error {
	proj, vmWorkspace, vmFile, err := composeVMPaths(vmName, cfg, vmRelComposeFile)
	if err != nil {
		return err
	}

	argv := []string{"sudo", "nerdctl", "compose",
		"-p", proj, "-f", vmFile, "--project-directory", vmWorkspace, "down"}
	if dropVolumes {
		argv = append(argv, "-v")
	}

	out, cerr := runShellExec(vmName, argv...)
	if lf, lerr := openTruncLog(cfg.ComposeLogPath()); lerr == nil {
		_, _ = lf.Write(out)
		_ = lf.Close()
	}
	if cerr != nil {
		return subprocess.WrapExitError(fmt.Sprintf("Failed to tear compose stack down (see %s)", cfg.ComposeLogPath()), out, cerr)
	}

	fmt.Fprintf(os.Stdout, "✓ stopped stack %s (see %s)\n", proj, cfg.ComposeLogPath())
	return nil
}

func ComposeLogs(vmName string, cfg config.Config, vmRelComposeFile, service string, follow bool, tail int) error {
	proj, vmWorkspace, vmFile, err := composeVMPaths(vmName, cfg, vmRelComposeFile)
	if err != nil {
		return err
	}

	argv := []string{"sudo", "nerdctl", "compose",
		"-p", proj, "-f", vmFile, "--project-directory", vmWorkspace, "logs"}
	if follow {
		argv = append(argv, "-f")
	}
	if tail > 0 {
		argv = append(argv, "--tail", strconv.Itoa(tail))
	}
	if service != "" {
		argv = append(argv, service)
	}

	if follow {
		return classifyComposeExit("Failed to stream compose logs", runShellStream(vmName, argv...))
	}

	out, cerr := runShellExec(vmName, argv...)
	_, _ = os.Stdout.Write(out)
	return classifyComposeExit("Failed to read compose logs", cerr)
}

func ComposePs(vmName string, cfg config.Config, vmRelComposeFile string) error {
	proj, vmWorkspace, vmFile, err := composeVMPaths(vmName, cfg, vmRelComposeFile)
	if err != nil {
		return err
	}

	out, cerr := runShellExec(vmName, "sudo", "nerdctl", "compose",
		"-p", proj, "-f", vmFile, "--project-directory", vmWorkspace, "ps")
	_, _ = os.Stdout.Write(out)
	return classifyComposeExit("Failed to list compose services", cerr)
}

func ComposeRestart(vmName string, cfg config.Config, vmRelComposeFile, service string) error {
	proj, vmWorkspace, vmFile, err := composeVMPaths(vmName, cfg, vmRelComposeFile)
	if err != nil {
		return err
	}

	argv := []string{"sudo", "nerdctl", "compose",
		"-p", proj, "-f", vmFile, "--project-directory", vmWorkspace, "restart"}
	if service != "" {
		argv = append(argv, service)
	}

	out, cerr := runShellExec(vmName, argv...)
	_, _ = os.Stdout.Write(out)
	return classifyComposeExit("Failed to restart compose services", cerr)
}
