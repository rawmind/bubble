package vm

import (
	"bytes"
	"encoding/json"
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
	Networks map[string]yaml.Node      `yaml:"networks"`
}

type composeService struct {
	Build     yaml.Node   `yaml:"build"`
	Volumes   []yaml.Node `yaml:"volumes"`
	EnvFile   yaml.Node   `yaml:"env_file"`
	Ports     []yaml.Node `yaml:"ports"`
	DependsOn yaml.Node   `yaml:"depends_on"`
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

func ValidateComposeServices(composeFilePath string, requested []string) error {
	if len(requested) == 0 {
		return nil
	}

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

	for _, req := range requested {
		if _, ok := doc.Services[req]; !ok {
			return fmt.Errorf("bubble: error: no such service %s (available: %s)", req, strings.Join(names, ", "))
		}
	}
	return nil
}

func dependsOnNames(node yaml.Node) []string {
	switch node.Kind {
	case yaml.SequenceNode:
		var names []string
		for _, item := range node.Content {
			if item.Kind == yaml.ScalarNode {
				names = append(names, item.Value)
			}
		}
		return names
	case yaml.MappingNode:
		var names []string
		for i := 0; i+1 < len(node.Content); i += 2 {
			names = append(names, node.Content[i].Value)
		}
		return names
	}
	return nil
}

func startClosure(doc composeDoc, requested []string) map[string]bool {
	set := make(map[string]bool)
	var visit func(name string)
	visit = func(name string) {
		if set[name] {
			return
		}
		svc, ok := doc.Services[name]
		if !ok {
			return
		}
		set[name] = true
		for _, dep := range dependsOnNames(svc.DependsOn) {
			visit(dep)
		}
	}
	for _, name := range requested {
		visit(name)
	}
	return set
}

func validHostPort(n int) bool {
	return n >= 1 && n <= 65535
}

func parseHostPortLiteral(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, "$-") {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || !validHostPort(n) {
		return 0, false
	}
	return n, true
}

func parseHostPortField(field string) (int, bool) {
	field = strings.TrimSpace(field)
	if i := strings.Index(field, "/"); i >= 0 {
		field = field[:i]
	}
	segs := strings.Split(field, ":")
	switch len(segs) {
	case 2:
		return parseHostPortLiteral(segs[0])
	case 3:
		return parseHostPortLiteral(segs[1])
	default:
		return 0, false
	}
}

func hostPortFromNode(node yaml.Node) (int, bool) {
	switch node.Kind {
	case yaml.ScalarNode:
		return parseHostPortField(node.Value)
	case yaml.MappingNode:
		var m struct {
			Published yaml.Node `yaml:"published"`
		}
		if err := node.Decode(&m); err != nil {
			return 0, false
		}
		return parseHostPortLiteral(m.Published.Value)
	}
	return 0, false
}

func desiredHostPorts(composeFilePath string, services []string) ([]int, error) {
	data, err := os.ReadFile(composeFilePath)
	if err != nil {
		return nil, err
	}

	var doc composeDoc
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}

	var closure map[string]bool
	if len(services) > 0 {
		closure = startClosure(doc, services)
	}

	seen := make(map[int]struct{})
	var ports []int
	for name, svc := range doc.Services {
		if closure != nil && !closure[name] {
			continue
		}
		for _, node := range svc.Ports {
			if n, ok := hostPortFromNode(node); ok {
				if _, dup := seen[n]; !dup {
					seen[n] = struct{}{}
					ports = append(ports, n)
				}
			}
		}
	}
	sort.Ints(ports)
	return ports, nil
}

func composeProjectFromLabels(labels string) string {
	const key = "com.docker.compose.project="
	for _, kv := range strings.Split(labels, ",") {
		kv = strings.TrimSpace(kv)
		if strings.HasPrefix(kv, key) {
			return strings.TrimPrefix(kv, key)
		}
	}
	return ""
}

func publishedHostPorts(ports string) []int {
	var out []int
	for _, frag := range strings.Split(ports, ",") {
		frag = strings.TrimSpace(frag)
		arrow := strings.Index(frag, "->")
		if arrow < 0 {
			continue
		}
		bind := frag[:arrow]
		colon := strings.LastIndex(bind, ":")
		if colon < 0 {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimSpace(bind[colon+1:])); err == nil && validHostPort(n) {
			out = append(out, n)
		}
	}
	return out
}

func parseRunningHostPorts(psJSON string) (map[int]string, error) {
	result := make(map[int]string)
	for _, line := range strings.Split(psJSON, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row struct {
			Ports  string `json:"Ports"`
			Labels string `json:"Labels"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			continue
		}
		project := composeProjectFromLabels(row.Labels)
		for _, port := range publishedHostPorts(row.Ports) {
			if _, exists := result[port]; !exists {
				result[port] = project
			}
		}
	}
	return result, nil
}

func preflightSharedPortCollision(vmName string, cfg config.Config, composeFilePath string, services []string) error {
	desired, err := desiredHostPorts(composeFilePath, services)
	if err != nil || len(desired) == 0 {
		return nil
	}

	out, err := runShellExec(vmName, "sudo", "nerdctl", "ps", "--format", "{{json .}}")
	if err != nil {
		return nil
	}

	running, err := parseRunningHostPorts(string(out))
	if err != nil {
		return nil
	}

	ownProject := composeProjectNameFor(cfg.Name)
	for _, port := range desired {
		sibling, held := running[port]
		if !held || sibling == ownProject {
			continue
		}
		return fmt.Errorf("bubble: error: host port %d is already published by sibling stack %q in the shared VM — stop it (bubble compose down in that project) or change this stack's published port before retrying", port, sibling)
	}
	return nil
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

func declaredNetworkKeys(composeFileData []byte) ([]string, error) {
	var doc composeDoc
	if err := yaml.Unmarshal(composeFileData, &doc); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(doc.Networks))
	for k := range doc.Networks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

func composeNetworkOverrideYAML(networkKeys []string, netName string) ([]byte, error) {
	nets := make(map[string]map[string]any, len(networkKeys))
	for _, k := range networkKeys {
		nets[k] = map[string]any{"name": netName, "external": true}
	}
	return yaml.Marshal(map[string]any{"networks": nets})
}

func stageComposeNetworkOverride(vmName, proj string, override []byte) (string, error) {
	tmp, err := os.CreateTemp("", "bubble-compose-override-*.yaml")
	if err != nil {
		return "", fmt.Errorf("bubble: error: could not stage compose network override: %w", err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(override); err != nil {
		tmp.Close()
		return "", fmt.Errorf("bubble: error: could not stage compose network override: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("bubble: error: could not stage compose network override: %w", err)
	}

	dst := "/tmp/bubble-compose-override-" + proj + ".yaml"
	if out, err := runCopy(tmp.Name(), vmName+":"+dst); err != nil {
		return "", subprocess.WrapExitError("Failed to copy compose network override into VM", out, err)
	}
	return dst, nil
}

func composeUpNetworkOverride(vmName, proj, netName, hostComposeFile string) (string, error) {
	data, err := os.ReadFile(hostComposeFile)
	if err != nil {
		return "", nil
	}
	keys, err := declaredNetworkKeys(data)
	if err != nil {
		return "", nil
	}
	if len(keys) == 0 {
		return "", nil
	}
	override, err := composeNetworkOverrideYAML(keys, netName)
	if err != nil {
		return "", fmt.Errorf("bubble: error: could not build compose network override: %w", err)
	}
	return stageComposeNetworkOverride(vmName, proj, override)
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

func staleBridgeRemediation(vmName string, cfg config.Config, netName string) error {
	bridge := bridgeInterfaceFor(netName)
	if cfg.IsShared(vmName) {
		return fmt.Errorf("bubble: error: the project network could not be recreated because a previous down left a stale %s bridge — run 'sudo ip link delete %s' inside the shared VM %s and retry; leave the shared VM itself running", bridge, bridge, SharedVMName)
	}
	return fmt.Errorf("bubble: error: the project network could not be recreated because a previous down left a stale %s bridge — run 'sudo ip link delete %s' inside the sandbox VM (or 'bubble destroy' to clear it wholesale), then retry", bridge, bridge)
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

var readWorkspaceFile = func(vmName, vmFile string, limit int) ([]byte, error) {
	quoted := shellSingleQuote(vmFile)
	script := "[ -f " + quoted + " ] || { echo 'not a regular file' >&2; exit 1; }; head -c " + strconv.Itoa(limit) + " " + quoted
	out, errOut, err := runShellOutput(vmName, "sudo", "sh", "-c", script)
	if err != nil {
		return nil, subprocess.WrapExitError(fmt.Sprintf("Failed to read %s inside the sandbox", vmFile), errOut, err)
	}
	return out, nil
}

var checkComposeDrift = guardAgainstComposeDrift

func guardAgainstComposeDrift(vmName string, cfg config.Config, projectDir, vmRelComposeFile string) error {
	hostFile := filepath.Join(projectDir, vmRelComposeFile)
	hostData, err := os.ReadFile(hostFile)
	if err != nil {
		return fmt.Errorf("bubble: error: could not read compose file %q: %w", hostFile, err)
	}
	_, _, vmFile, err := composeVMPaths(vmName, cfg, vmRelComposeFile)
	if err != nil {
		return err
	}
	vmData, err := readWorkspaceFile(vmName, vmFile, len(hostData)+1)
	if err != nil {
		return err
	}
	if !bytes.Equal(hostData, vmData) {
		return fmt.Errorf("bubble: error: %s differs between the host project and the sandbox workspace (%s) — bubble checks the host file but the stack runs the sandbox copy, so it will not start one it has not checked. Make the two files match: bring the sandbox's version out with `bubble export`, make the same edit inside `bubble shell`, or run any command with `bubble run` (without --no-sync, with your usual flags) to re-import the host project (this discards unexported sandbox changes)", vmRelComposeFile, vmFile)
	}
	return nil
}

func ComposeUp(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, noSync bool, services []string) error {
	if err := ensureShellImage(vmName, cfg); err != nil {
		return err
	}

	if !noSync {
		if err := ensureWorkspacePopulated(vmName, cfg, projectDir); err != nil {
			return err
		}
		if err := checkComposeDrift(vmName, cfg, projectDir, vmRelComposeFile); err != nil {
			return err
		}
	} else if err := refuseUnfinishedWorkspace(vmName, cfg); err != nil {
		return err
	}

	if cfg.IsShared(vmName) {
		if err := preflightSharedPortCollision(vmName, cfg, filepath.Join(projectDir, vmRelComposeFile), services); err != nil {
			return err
		}
	}

	netName := networkNameFor(cfg.Name)
	if err := EnsureNetwork(vmName, cfg, netName); err != nil {
		if isStaleBridgeError(strings.ToLower(err.Error())) {
			return staleBridgeRemediation(vmName, cfg, netName)
		}
		return err
	}

	proj, vmWorkspace, vmFile, err := composeVMPaths(vmName, cfg, vmRelComposeFile)
	if err != nil {
		return err
	}

	composeArgs := []string{"sudo", "nerdctl", "compose", "-p", proj, "-f", vmFile}

	overridePath, err := composeUpNetworkOverride(vmName, proj, netName, filepath.Join(projectDir, vmRelComposeFile))
	if err != nil {
		return err
	}
	if overridePath != "" {
		composeArgs = append(composeArgs, "-f", overridePath)
	}

	composeArgs = append(composeArgs, "--project-directory", vmWorkspace, "up", "-d")
	composeArgs = append(composeArgs, services...)

	out, cerr := runShellExec(vmName, composeArgs...)
	if lf, lerr := openTruncLog(cfg.ComposeLogPath()); lerr == nil {
		_, _ = lf.Write(out)
		_ = lf.Close()
	}
	if cerr != nil {
		if isStaleBridgeError(strings.ToLower(string(out))) {
			return staleBridgeRemediation(vmName, cfg, netName)
		}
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
