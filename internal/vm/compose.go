package vm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"

	"bubble/internal/config"
	"bubble/internal/network"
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
	Volumes   []yaml.Node `yaml:"volumes"`
	EnvFile   yaml.Node   `yaml:"env_file"`
	Ports     []yaml.Node `yaml:"ports"`
	DependsOn yaml.Node   `yaml:"depends_on"`
	Name      yaml.Node   `yaml:"container_name"`
}

func withinDir(base, target string) bool {
	base = filepath.Clean(base)
	target = filepath.Clean(target)
	return target == base || strings.HasPrefix(target, base+string(os.PathSeparator))
}

func runComposePreflight(cwd, composeFilePath string) error {
	data, err := os.ReadFile(composeFilePath)
	if err != nil {
		return fmt.Errorf("bubble: error: could not read compose file %q: %w", composeFilePath, err)
	}
	return checkComposeDocument(data, cwd, true, composeFilePath)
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

	doc, err := parseCompose(data, composeFilePath)
	if err != nil {
		return err
	}
	names := sortedKeys(doc.Services)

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

func desiredHostPorts(doc composeDoc, services []string) []int {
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
	return ports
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

func preflightSharedPortCollision(vmName string, cfg config.Config, doc composeDoc, services []string) error {
	desired := desiredHostPorts(doc, services)
	if len(desired) == 0 {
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

	ownProject := network.ComposeProject(cfg.Name)
	for _, port := range desired {
		sibling, held := running[port]
		if !held || sibling == ownProject {
			continue
		}
		return fmt.Errorf("bubble: error: host port %d is already published by sibling stack %q in the shared VM — stop it (bubble compose down in that project) or change this stack's published port before retrying", port, sibling)
	}
	return nil
}

func desiredContainerNames(doc composeDoc, services []string) map[string]bool {
	var closure map[string]bool
	if len(services) > 0 {
		closure = startClosure(doc, services)
	}
	names := map[string]bool{}
	for name, svc := range doc.Services {
		if closure != nil && !closure[name] {
			continue
		}
		if svc.Name.Kind == yaml.ScalarNode && svc.Name.Value != "" {
			names[svc.Name.Value] = true
		}
	}
	return names
}

func preflightSharedNameCollision(vmName string, cfg config.Config, doc composeDoc, services []string) error {
	wanted := desiredContainerNames(doc, services)
	if len(wanted) == 0 {
		return nil
	}
	out, err := answerFromVM(vmName, "sudo", "nerdctl", "ps", "-a", "--format", "{{json .}}")
	if err != nil {
		return subprocess.WrapExitError("Failed to list the containers in the shared VM", out, err)
	}
	own := network.ComposeProject(cfg.Name)
	for _, line := range strings.Split(string(out), "\n") {
		var row psRow
		if strings.TrimSpace(line) == "" || json.Unmarshal([]byte(line), &row) != nil || !wanted[row.Names] {
			continue
		}
		holder := composeProjectFromLabels(row.Labels)
		if holder == own {
			continue
		}
		who := "a container that is not part of any compose stack"
		if holder != "" {
			who = fmt.Sprintf("compose stack %q of another project", holder)
		}
		return fmt.Errorf("bubble: error: container_name %q is already used in the shared VM by %s. Every project in the shared VM shares one set of container names, so remove or rename container_name in this compose file, or take down the other project's stack first, from that project's folder", row.Names, who)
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
		if !containsAny(line, "Creating", "Re-creating", "Created", "Starting", "Started", "Running") {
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
	proj = network.ComposeProject(cfg.Name)
	return proj, vmWorkspace, vmFile, nil
}

func isStaleBridgeError(msg string) bool {
	return strings.Contains(msg, "already has an ip address different from")
}

func staleBridgeRemediation(vmName string, cfg config.Config, netName string) error {
	bridge := network.BridgeFor(netName)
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
		return &subprocess.SilentExitError{Code: subprocess.ExitCodeOf(exitErr)}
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

var loadComposeFile = readComposeFile

func readComposeFile(vmName string, cfg config.Config, projectDir, vmRelComposeFile string) ([]byte, error) {
	_, _, vmFile, err := composeVMPaths(vmName, cfg, vmRelComposeFile)
	if err != nil {
		return nil, err
	}
	hostFile := filepath.Join(projectDir, vmRelComposeFile)
	hostData, err := os.ReadFile(hostFile)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not read compose file %q: %w", hostFile, err)
	}
	vmData, err := readWorkspaceFile(vmName, vmFile, len(hostData)+1)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(hostData, vmData) {
		return nil, fmt.Errorf("bubble: error: %s differs between the host project and the sandbox workspace (%s) — the stack runs the sandbox copy, so bubble will not start one that differs from yours. Make the two files match: bring the sandbox's version out with `bubble export`, make the same edit inside `bubble shell`, or run `bubble reset` to re-import the host project (reset discards unexported sandbox changes)", vmRelComposeFile, vmFile)
	}
	return vmData, nil
}

const composeMaxReplacements = 100

var composeNameInUse = regexp.MustCompile(`is already used by ID \\*"([0-9a-f]+)`)

func runComposeUp(vmName string, args []string) ([]byte, error) {
	var all []byte
	replaced := map[string]bool{}
	for {
		out, err := runShellExec(vmName, args...)
		all = append(all, out...)
		holder := composeNameInUse.FindSubmatch(out)
		if err == nil || holder == nil || replaced[string(holder[1])] || len(replaced) == composeMaxReplacements {
			return all, err
		}
		replaced[string(holder[1])] = true
	}
}

func ComposeUp(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, services []string) error {
	if err := ensureShellImage(vmName, cfg); err != nil {
		return err
	}

	session, err := joinSession(cfg, workspaceNoticeWriter)
	if err != nil {
		return err
	}
	defer session.release()

	if err := ensureWorkspacePopulated(vmName, cfg, projectDir); err != nil {
		return err
	}
	warnMissingCopyRecords(workspaceNoticeWriter, cfg)

	unlock, err := startComposeChange(vmName, cfg)
	if err != nil {
		return err
	}
	defer unlock()

	proj, vmWorkspace, vmFile, err := composeVMPaths(vmName, cfg, vmRelComposeFile)
	if err != nil {
		return err
	}
	data, err := loadComposeFile(vmName, cfg, projectDir, vmRelComposeFile)
	if err != nil {
		return err
	}
	data, err = rewriteCompose(data, vmFile)
	if err != nil {
		return err
	}
	if err := checkComposeDocument(data, vmWorkspace, false, vmFile); err != nil {
		return err
	}
	doc, err := parseCompose(data, vmFile)
	if err != nil {
		return err
	}
	paths, err := secureComposePaths(vmName, proj, vmWorkspace, vmFile, doc)
	if err != nil {
		return err
	}
	if data, err = useSafeComposePaths(data, paths, vmFile); err != nil {
		return err
	}

	if cfg.IsShared(vmName) {
		if err := claimComposeVolumes(vmName, proj, vmFile, doc); err != nil {
			return err
		}
		if err := preflightSharedPortCollision(vmName, cfg, doc, services); err != nil {
			return err
		}
		if err := preflightSharedNameCollision(vmName, cfg, doc, services); err != nil {
			return err
		}
	}

	netName := network.ComposeNetwork(cfg.Name)
	if err := network.Ensure(Guest(vmName), netName); err != nil {
		if isStaleBridgeError(strings.ToLower(err.Error())) {
			return staleBridgeRemediation(vmName, cfg, netName)
		}
		return err
	}

	override, err := composeOverride(doc, netName)
	if err != nil {
		return err
	}
	stagedFile, stagedOverride, cleanup, err := stageComposeFiles(vmName, proj, data, override)
	if err != nil {
		return err
	}
	defer cleanup()

	if out, err := runShellExec(vmName, "sudo", "sh", "-c", limitMemoryScript); err != nil {
		return subprocess.WrapExitError("Failed to limit the memory of the stack", out, err)
	}

	composeArgs := []string{"sudo", "nerdctl", "compose", "-p", proj, "-f", stagedFile, "-f", stagedOverride}
	composeArgs = append(composeArgs, "--project-directory", filepath.Dir(paths.Envs[".env"]), "up", "-d")
	composeArgs = append(composeArgs, services...)

	out, cerr := runComposeUp(vmName, composeArgs)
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

	if err := verifyServicesSandboxed(vmName, proj); err != nil {
		return err
	}
	if err := settleComposePaths(vmName, proj); err != nil {
		return err
	}

	fmt.Fprintf(os.Stdout, "→ network %s ready\n", netName)
	fmt.Fprintf(os.Stdout, "✓ started %d services (see %s)\n", countStarted(out), cfg.ComposeLogPath())
	return nil
}

func ComposeDown(vmName string, cfg config.Config, _, _ string, dropVolumes bool) error {
	unlock, err := startComposeChange(vmName, cfg)
	if err != nil {
		return err
	}
	defer unlock()

	proj := network.ComposeProject(cfg.Name)
	services, err := composeStackServices(vmName, proj)
	if err != nil {
		return err
	}
	var volumes []string
	if dropVolumes {
		if volumes, err = composeStackVolumes(vmName, proj); err != nil {
			return err
		}
	}
	argv, cleanup, err := stageComposeStack(vmName, cfg, services, volumes, true)
	if err != nil {
		return err
	}
	defer cleanup()

	argv = append(argv, "down")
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

	if err := dropComposePaths(vmName, proj); err != nil {
		slog.Warn("could not remove the mounts of the stopped stack", "err", err)
	}

	fmt.Fprintf(os.Stdout, "✓ stopped stack %s (see %s)\n", proj, cfg.ComposeLogPath())
	return nil
}

func ComposeLogs(vmName string, cfg config.Config, _, service string, follow bool, tail int) error {
	services, err := composeStackServices(vmName, network.ComposeProject(cfg.Name))
	if err != nil {
		return err
	}
	if err := requireComposeService(services, service); err != nil {
		return err
	}
	argv, cleanup, err := stageComposeStack(vmName, cfg, services, nil, false)
	if err != nil {
		return err
	}
	defer cleanup()

	argv = append(argv, "logs")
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

func ComposePs(vmName string, cfg config.Config, _ string) error {
	services, err := composeStackServices(vmName, network.ComposeProject(cfg.Name))
	if err != nil {
		return err
	}
	argv, cleanup, err := stageComposeStack(vmName, cfg, services, nil, false)
	if err != nil {
		return err
	}
	defer cleanup()

	out, cerr := runShellExec(vmName, append(argv, "ps")...)
	_, _ = os.Stdout.Write(out)
	return classifyComposeExit("Failed to list compose services", cerr)
}

func ComposeRestart(vmName string, cfg config.Config, _, service string) error {
	session, err := joinSession(cfg, workspaceNoticeWriter)
	if err != nil {
		return err
	}
	defer session.release()

	unlock, err := startComposeChange(vmName, cfg)
	if err != nil {
		return err
	}
	defer unlock()

	services, err := composeStackServices(vmName, network.ComposeProject(cfg.Name))
	if err != nil {
		return err
	}
	if err := requireComposeService(services, service); err != nil {
		return err
	}
	if err := refreshComposePaths(vmName, cfg); err != nil {
		return err
	}
	argv, cleanup, err := stageComposeStack(vmName, cfg, services, nil, service == "")
	if err != nil {
		return err
	}
	defer cleanup()

	argv = append(argv, "restart")
	if service != "" {
		argv = append(argv, service)
	}

	out, cerr := runShellExec(vmName, argv...)
	_, _ = os.Stdout.Write(out)
	return classifyComposeExit("Failed to restart compose services", cerr)
}
