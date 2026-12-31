package vm

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/creack/pty"
	"golang.org/x/term"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
	"bubble/internal/logging"
	"bubble/internal/network"
	"bubble/internal/readout"
	"bubble/internal/subprocess"
)

var runBuildImage = buildImage

var execCommand = exec.Command
var termMakeRaw = term.MakeRaw
var termRestore = term.Restore

var isTerminal = func(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

const (
	kittyKeyboardOff = "\x1b[<99u"
	modifiedKeysOff  = "\x1b[>4m"
	mouseOff         = "\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l"
	focusAndPasteOff = "\x1b[?1004l\x1b[?2004l"
	normalKeypad     = "\x1b[?1l\x1b>"
	normalScreen     = "\x1b[?2026l\x1b[?1047l\x1b[?25h\x1b[0m"
	terminalModesOff = kittyKeyboardOff + modifiedKeysOff + mouseOff + focusAndPasteOff + normalKeypad + normalScreen
)

var muteStderr = logging.MuteStderr
var unmuteStderr = logging.UnmuteStderr

type workspaceState string

const (
	sandboxRuntime     = "runsc"
	sandboxSecurityOpt = "no-new-privileges"
	unusedDetachKeys   = "ctrl-^,ctrl-_,ctrl-^,ctrl-_,ctrl-^,ctrl-_,ctrl-^,ctrl-_"
)

const (
	workspaceAbsent    workspaceState = "absent"
	workspaceEmpty     workspaceState = "empty"
	workspacePopulated workspaceState = "populated"
	workspaceNotADir   workspaceState = "notadir"
)

const (
	workspaceReadoutPopulated       = string(workspacePopulated)
	workspaceReadoutPendingReimport = "populated (will be re-imported from the host on next entry)"
)

var workspaceNoticeWriter io.Writer = os.Stderr

const (
	workspaceProbeTokenPrefix  = "bubble-ws:"
	workspaceMarkerTokenPrefix = "bubble-mark:"
)

const workspaceProbeEcho = "  echo '" + workspaceProbeTokenPrefix + " "

const workspaceProbeScript = `if [ -e "$WS" ] && [ ! -d "$WS" ]; then
` + workspaceProbeEcho + string(workspaceNotADir) + `'
elif [ ! -d "$WS" ]; then
` + workspaceProbeEcho + string(workspaceAbsent) + `'
elif [ -z "$(ls -A "$WS" 2>/dev/null)" ]; then
` + workspaceProbeEcho + string(workspaceEmpty) + `'
else
` + workspaceProbeEcho + string(workspacePopulated) + `'
fi`

func runWithTerminalRestoreOnPanic(fd int, oldState *term.State, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			_ = termRestore(fd, oldState)
			panic(r)
		}
	}()
	fn()
}

var hostTerminalEnvVars = []string{"TERM", "TERM_PROGRAM", "TERM_PROGRAM_VERSION", "COLORTERM"}

func hostTerminalEnv() []string {
	var pairs []string
	for _, key := range hostTerminalEnvVars {
		if val, ok := os.LookupEnv(key); ok {
			pairs = append(pairs, key+"="+val)
		}
	}
	return pairs
}

func buildContainerRunArgs(vmName, vmWorkspacePath string, cfg config.Config, terminalEnv []string, networkName string, containerName string) ([]string, error) {
	return buildContainerArgs(vmName, vmWorkspacePath, cfg, terminalEnv, networkName, []string{"-it", "--detach-keys", unusedDetachKeys, "--name", containerName}, []string{"bash", "-l"})
}

func buildContainerCommandArgs(vmName, vmWorkspacePath string, cfg config.Config, networkName string, containerName string, command []string) ([]string, error) {
	containerCmd := append([]string{"bash", "-lc", `exec "$@"`, "bubble-run"}, command...)
	return buildContainerArgs(vmName, vmWorkspacePath, cfg, nil, networkName, []string{"-i", "--name", containerName}, containerCmd)
}

func buildContainerArgs(vmName, vmWorkspacePath string, cfg config.Config, terminalEnv []string, networkName string, runFlags []string, containerCmd []string) ([]string, error) {
	imageTag := imageTagFor(vmName, cfg)
	sessionLabel := cfg.Name
	runUser := cfg.ContainerdUser
	slog.Debug("entering sandbox shell", "vmName", vmName, "vmWorkspacePath", vmWorkspacePath, "imageTag", imageTag, "runUser", runUser)
	args := []string{
		"shell", vmName, "--",
		"sudo", "nerdctl", "run", "--rm",
	}
	args = append(args, runFlags...)
	args = append(args,
		"--runtime", sandboxRuntime,
		"--security-opt="+sandboxSecurityOpt,
		"--user", runUser,
	)
	if networkName != "" {
		args = append(args, "--network", networkName)
	}
	if cfg.SandboxMAC != "" {
		args = append(args, "--mac-address", cfg.SandboxMAC)
	}
	proxyArgs, err := network.ProxyArgs(cfg, networkName)
	if err != nil {
		return nil, err
	}
	args = append(args, proxyArgs...)
	for _, kv := range terminalEnv {
		args = append(args, "-e", kv)
	}
	mountSet, err := MountSetFor(vmName, cfg)
	if err != nil {
		return nil, err
	}
	for _, m := range mountSet.Directories {
		args = append(args, "-v", m.VMPath+":"+m.ContainerEntry.Path)
	}
	for _, m := range mountSet.Files {
		args = append(args, "-v", m.VMPath+":"+m.ContainerEntry.Path)
	}
	mainName, err := mainRepoName(cfg)
	if err != nil {
		return nil, err
	}
	repoMounts, err := addedRepoMounts(vmName, cfg)
	if err != nil {
		return nil, err
	}
	args = append(args, "-e", "BUBBLE_DIR="+workspaceMountPoint(cfg, mainName))
	args = append(args, "-v", vmWorkspacePath+":"+workspaceMountPoint(cfg, mainName))
	args = append(args, repoMounts...)
	args = append(args,
		"-w", workspaceMountPoint(cfg, mainName),
		"--label", "bubble.session="+sessionLabel,
		imageTag,
	)
	return append(args, containerCmd...), nil
}

var newContainerName = func(cfg config.Config, kind string) (string, error) {
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return "", fmt.Errorf("bubble: error: could not generate a sandbox container name: %w", err)
	}
	return cfg.Name + "-" + kind + "-" + hex.EncodeToString(suffix), nil
}

var notifyRunSignals = func(c chan<- os.Signal) {
	signal.Notify(c, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

var stopRunSignals = func(c chan<- os.Signal) {
	signal.Stop(c)
}

var runContainerCommand = func(vmName string, cfg config.Config, networkName string, command []string, stdin io.Reader, stdout, stderr io.Writer) error {
	announceNetworkAttach(stderr, networkName)

	vmWorkspacePath, err := workspaceDestFor(vmName, cfg)
	if err != nil {
		return err
	}

	containerName, err := newContainerName(cfg, "run")
	if err != nil {
		return err
	}

	args, err := buildContainerCommandArgs(vmName, vmWorkspacePath, cfg, networkName, containerName, command)
	if err != nil {
		return err
	}
	cmd := execCommand("limactl", guardRunStart(args, containerName)...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	slog.Debug("exec", "argv", cmd.Args)

	sigs := make(chan os.Signal, 2)
	notifyRunSignals(sigs)
	defer stopRunSignals(sigs)

	select {
	case sig := <-sigs:
		return &subprocess.InterruptedError{Signal: sig, Err: fmt.Errorf("bubble: error: interrupted by %s before the command started", sig)}
	default:
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	client := containerClient{
		wait:  cmd.Wait,
		kill:  func() { _ = cmd.Process.Kill() },
		ended: func() {},
	}
	return waitForRun(client, sigs, vmName, containerName, stderr)
}

var runContainerShell = func(vmName string, cfg config.Config, networkName string, stdin io.Reader, stdout, stderr io.Writer) error {
	announceNetworkAttach(stderr, networkName)

	vmWorkspacePath, err := workspaceDestFor(vmName, cfg)
	if err != nil {
		return err
	}

	containerName, err := newContainerName(cfg, "shell")
	if err != nil {
		return err
	}

	args, err := buildContainerRunArgs(vmName, vmWorkspacePath, cfg, hostTerminalEnv(), networkName, containerName)
	if err != nil {
		return err
	}
	cmd := execCommand("limactl", guardRunStart(args, containerName)...)
	slog.Debug("exec", "argv", cmd.Args)

	sigs := make(chan os.Signal, 2)
	notifyRunSignals(sigs)
	defer stopRunSignals(sigs)

	brokenPipes := make(chan os.Signal, 1)
	signal.Notify(brokenPipes, syscall.SIGPIPE)
	defer signal.Stop(brokenPipes)

	muteStderr()
	defer unmuteStderr()

	oldState, err := termMakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		return err
	}
	var restoreOnce sync.Once
	restoreTerminal := func() {
		restoreOnce.Do(func() {
			if restoreErr := termRestore(int(os.Stdin.Fd()), oldState); restoreErr != nil {
				fmt.Fprintf(os.Stderr, "bubble: warning: failed to restore terminal mode: %v\n", restoreErr)
			}
			if isTerminal(stdout) {
				_, _ = io.WriteString(stdout, terminalModesOff)
			}
		})
	}
	defer restoreTerminal()

	select {
	case sig := <-sigs:
		return &subprocess.InterruptedError{Signal: sig, Err: fmt.Errorf("bubble: error: interrupted by %s before the session started", sig)}
	default:
	}

	ptmx, err := pty.Start(cmd)
	if err != nil {
		return err
	}
	defer func() { _ = ptmx.Close() }()

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer func() { signal.Stop(winch); close(winch) }()

	go runWithTerminalRestoreOnPanic(int(os.Stdin.Fd()), oldState, func() {
		_ = pty.InheritSize(os.Stdin, ptmx)
		for range winch {
			_ = pty.InheritSize(os.Stdin, ptmx)
		}
	})
	go runWithTerminalRestoreOnPanic(int(os.Stdin.Fd()), oldState, func() { _, _ = io.Copy(ptmx, stdin) })

	client := containerClient{
		wait: func() error {
			_, _ = io.Copy(stdout, ptmx)
			_ = ptmx.Close()
			return cmd.Wait()
		},
		kill:        func() { _ = cmd.Process.Kill() },
		ended:       restoreTerminal,
		trustsExit0: true,
	}
	return waitForRun(client, sigs, vmName, containerName, stderr)
}

func buildRsyncArgs(ignoreMatcher IgnoreMatcher, source, dest string) []string {
	args := []string{"rsync", "-a", "--delete", "--delete-excluded"}
	args = append(args, ignoreMatcher.toRsyncArgs()...)
	args = append(args, source, dest)
	slog.Debug("rsync args", "args", args)
	return args
}

func stageSSHConfig(cfg config.Config, vmName string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("bubble: error: could not resolve home directory: %w", err)
	}
	src := filepath.Join(home, ".lima", vmName, "ssh.config")
	data, err := os.ReadFile(src)
	if err != nil {
		return "", fmt.Errorf("bubble: error: could not read Lima ssh config %q: %w", src, err)
	}
	if err := os.MkdirAll(cfg.SandboxDir, 0o755); err != nil {
		return "", fmt.Errorf("bubble: error: could not stage Lima ssh config: %w", err)
	}
	staged := filepath.Join(cfg.SandboxDir, "ssh.config")
	if err := os.WriteFile(staged, data, 0o644); err != nil {
		return "", fmt.Errorf("bubble: error: could not stage Lima ssh config: %w", err)
	}
	return staged, nil
}

func syncWorkspace(lock workspaceLock, vmName string, cfg config.Config, projectDir string) error {
	workspaceDest, err := workspaceDestFor(vmName, cfg)
	if err != nil {
		return err
	}
	return syncDir(lock, vmName, cfg, projectDir, workspaceDest, config.CopyRecordKey(""))
}

var recordedCopy = copyrecord.Run

func syncDir(lock workspaceLock, vmName string, cfg config.Config, source, dest, recordKey string) error {
	ignoreMatcher, err := readBubbleIgnore(source)
	if err != nil {
		return err
	}

	if out, err := runShellExec(vmName, "mkdir", "-p", dest); err != nil {
		return subprocess.WrapExitError("Failed to prepare sandbox workspace directory", out, err)
	}

	slog.Debug("syncing workspace", "source", source, "dest", dest)

	stagedPath, err := stageSSHConfig(cfg, vmName)
	if err != nil {
		return err
	}
	built := buildRsyncArgs(ignoreMatcher, source+"/", "lima-"+vmName+":"+dest+"/")[1:]
	split := len(built) - 2
	rsyncArgs := make([]string, 0, len(built)+3)
	rsyncArgs = append(rsyncArgs, built[:split]...)
	rsyncArgs = append(rsyncArgs, "-e", "ssh -F "+stagedPath, "--rsync-path=sudo rsync")
	rsyncArgs = append(rsyncArgs, built[split:]...)
	push := func() ([]string, error) {
		args := append(append([]string{}, rsyncArgs[:len(rsyncArgs)-2]...), copyrecord.PushFlags()...)
		args = append(args, rsyncArgs[len(rsyncArgs)-2:]...)
		if err := stopLeftoverCopy(vmName, dest); err != nil {
			return nil, err
		}
		out, err := runRsyncPush(args...)
		sent, err := copyrecord.PushResult(out, err)
		if err != nil {
			return nil, subprocess.WrapExitError("Failed to sync project into sandbox", out, err)
		}
		return sent, chownWorkspaceToRunUser(vmName, cfg, dest)
	}
	job := copyrecord.Job{
		Source:      source,
		Dir:         cfg.CopyRecordDir(recordKey),
		Filters:     ignoreMatcher.toRsyncArgs(),
		IgnoreRules: ignoreMatcher.rulesInOrder(),
		Notices:     workspaceNoticeWriter,
	}
	if err := recordedCopy(job, push); err != nil {
		return err
	}
	return saveCopyListing(lock, vmName, cfg, dest, job.Dir)
}

func repairRootOwnedWorkspaceFiles(vmName string, cfg config.Config, workspaceDest string) error {
	return chownWorkspaceToRunUser(vmName, cfg, workspaceDest, "--from=0")
}

func chownWorkspaceToRunUser(vmName string, cfg config.Config, workspaceDest string, filter ...string) error {
	uid, gid, err := readRunUserIDs(cfg)
	if err != nil {
		return err
	}
	args := append([]string{"sudo", "chown", "-Rh"}, filter...)
	if out, err := runShellExec(vmName, append(args, uid+":"+gid, workspaceDest)...); err != nil {
		return subprocess.WrapExitError("Failed to set sandbox workspace ownership", out, err)
	}

	return nil
}

func lastOutputToken(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return ""
}

func tokenAfterPrefix(out []byte, prefix string) (string, bool) {
	token := lastOutputToken(out)
	if !strings.HasPrefix(token, prefix+" ") {
		return token, false
	}
	return strings.TrimSpace(strings.TrimPrefix(token, prefix+" ")), true
}

const workspaceSentinelDirName = ".bubble-populated"
const workspaceCopyingSuffix = ".copying"
const workspaceCommitSuffix = ".commit"

func workspaceDestFor(vmName string, cfg config.Config) (string, error) {
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return "", err
	}
	return guestHome + "/" + workspaceRelPathFor(vmName, cfg), nil
}

var probeWorkspaceState = func(vmName string, cfg config.Config, workspaceDest string) (workspaceState, error) {
	script := "WS=" + shellSingleQuote(workspaceDest) + "\n" + workspaceProbeScript
	stdout, err := answerFromVM(vmName, "sudo", "sh", "-c", script)
	if err != nil {
		return "", subprocess.WrapExitError("Failed to inspect the sandbox workspace", stdout, err)
	}

	token, prefixed := tokenAfterPrefix(stdout, workspaceProbeTokenPrefix)
	if !prefixed {
		return "", fmt.Errorf("bubble: error: unexpected sandbox workspace probe output %q", token)
	}
	switch workspaceState(token) {
	case workspaceAbsent:
		return workspaceAbsent, nil
	case workspaceEmpty:
		return workspaceEmpty, nil
	case workspacePopulated:
		return workspacePopulated, nil
	case workspaceNotADir:
		return workspaceNotADir, nil
	default:
		return "", fmt.Errorf("bubble: error: unexpected sandbox workspace probe output %q", token)
	}
}

func workspaceSentinelPathFor(guestHome string, cfg config.Config) string {
	return guestHome + "/" + workspaceSentinelDirName + "/" + cfg.Name
}

var workspaceSyncSentinelPresent = func(vmName string, cfg config.Config) (bool, error) {
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return false, err
	}

	quoted := shellSingleQuote(workspaceSentinelPathFor(guestHome, cfg))
	script := "if [ -f " + quoted + " ]; then echo '" + workspaceMarkerTokenPrefix + " present'; else echo '" +
		workspaceMarkerTokenPrefix + " absent'; fi"
	stdout, stderr, err := runShellOutput(vmName, "sudo", "sh", "-c", script)
	if err != nil {
		return false, subprocess.WrapExitError("Failed to check sandbox workspace sync marker", stderr, err)
	}

	token, prefixed := tokenAfterPrefix(stdout, workspaceMarkerTokenPrefix)
	if !prefixed {
		return false, fmt.Errorf("bubble: error: unexpected sandbox workspace sync marker output %q", token)
	}
	switch token {
	case "present":
		return true, nil
	case "absent":
		return false, nil
	default:
		return false, fmt.Errorf("bubble: error: unexpected sandbox workspace sync marker output %q", token)
	}
}

var writeWorkspaceSyncSentinel = func(vmName string, cfg config.Config) error {
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return err
	}

	marker := workspaceSentinelPathFor(guestHome, cfg)
	script := "mkdir -p " + shellSingleQuote(guestHome+"/"+workspaceSentinelDirName) +
		" && touch " + shellSingleQuote(marker) +
		" && rm -f " + shellSingleQuote(marker+workspaceCopyingSuffix)
	if out, err := runShellExec(vmName, "sudo", "sh", "-c", script); err != nil {
		return subprocess.WrapExitError("Failed to record sandbox workspace sync marker", out, err)
	}

	return nil
}

var clearWorkspaceSyncSentinel = func(vmName string, cfg config.Config) error {
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return err
	}
	marker := workspaceSentinelPathFor(guestHome, cfg)
	script := "mkdir -p " + shellSingleQuote(guestHome+"/"+workspaceSentinelDirName) +
		" && touch " + shellSingleQuote(marker+workspaceCopyingSuffix) +
		" && rm -f " + shellSingleQuote(marker) + " " + shellSingleQuote(marker+workspaceCommitSuffix)
	if out, err := runShellExec(vmName, "sudo", "sh", "-c", script); err != nil {
		return subprocess.WrapExitError("Failed to clear sandbox workspace sync marker", out, err)
	}
	return nil
}

var workspaceCopyUnfinished = func(vmName string, cfg config.Config) (bool, error) {
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return false, err
	}
	marker := workspaceSentinelPathFor(guestHome, cfg)
	script := "if [ -e " + shellSingleQuote(marker+workspaceCopyingSuffix) + " ] && [ ! -f " + shellSingleQuote(marker) + " ]; then echo '" + workspaceMarkerTokenPrefix + " copying'; else echo '" +
		workspaceMarkerTokenPrefix + " idle'; fi"
	stdout, stderr, err := runShellOutput(vmName, "sudo", "sh", "-c", script)
	if err != nil {
		return false, subprocess.WrapExitError("Failed to check for an unfinished sandbox workspace copy", stderr, err)
	}
	token, prefixed := tokenAfterPrefix(stdout, workspaceMarkerTokenPrefix)
	if !prefixed || (token != "copying" && token != "idle") {
		return false, fmt.Errorf("bubble: error: unexpected sandbox workspace copy state %q", token)
	}
	return token == "copying", nil
}

var recordWorkspaceCommit = func(vmName string, cfg config.Config, commit string) error {
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return err
	}
	path := workspaceSentinelPathFor(guestHome, cfg) + workspaceCommitSuffix
	script := "echo " + shellSingleQuote(commit) + " > " + shellSingleQuote(path)
	if out, err := runShellExec(vmName, "sudo", "sh", "-c", script); err != nil {
		return subprocess.WrapExitError("Failed to record the copied host commit", out, err)
	}
	return nil
}

var recordedWorkspaceCommit = func(vmName string, cfg config.Config) (string, error) {
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return "", err
	}
	path := shellSingleQuote(workspaceSentinelPathFor(guestHome, cfg) + workspaceCommitSuffix)
	stdout, stderr, err := runShellOutput(vmName, "sudo", "sh", "-c", "if [ -f "+path+" ]; then head -c 128 "+path+"; fi")
	if err != nil {
		return "", subprocess.WrapExitError("Failed to read the copied host commit", stderr, err)
	}
	return strings.TrimSpace(string(stdout)), nil
}

func noteMovedHostCommit(w io.Writer, vmName string, cfg config.Config, projectDir string) {
	hostHEAD, err := hostGitHEAD(projectDir)
	if err != nil {
		return
	}
	copied, err := recordedWorkspaceCommit(vmName, cfg)
	if err != nil {
		slog.Debug("could not read the copied host commit", "err", err)
		return
	}
	if copied == hostHEAD || !hostHEADPattern.MatchString(copied) {
		return
	}
	fmt.Fprintf(w, "bubble: note: this sandbox's workspace was copied from host commit %.12s, but the host project is now at %.12s. Host changes are not copied in automatically; to start from the current host project, run `bubble reset`, which discards sandbox changes you have not exported.\n", copied, hostHEAD)
}

var warnMissingCopyRecords = defaultWarnMissingCopyRecords

func defaultWarnMissingCopyRecords(w io.Writer, cfg config.Config) {
	var missing, resets []string
	check := func(label, key, reset string) {
		_, err := copyrecord.Open(cfg.CopyRecordDir(key))
		switch {
		case errors.Is(err, copyrecord.ErrNoRecord):
			missing = append(missing, label)
			resets = append(resets, reset)
		case err != nil:
			fmt.Fprintf(w, "bubble: warning: `bubble export` will not work for %s: %s\n", label, strings.TrimPrefix(err.Error(), "bubble: error: "))
		}
	}
	check("the project", config.CopyRecordKey(""), "`bubble reset`")
	for _, repo := range cfg.AddedRepos {
		if repo.Writable {
			check("repo "+readout.Inline(repo.Name), config.CopyRecordKey(repo.Name), "`bubble reset --repo "+readout.Inline(repo.Name)+"`")
		}
	}
	if len(missing) == 0 {
		return
	}
	fmt.Fprintf(w, "bubble: warning: this sandbox has no record of what was copied in for %s, so `bubble export` will refuse. It was probably set up by an older bubble. To keep the work in it, export it with the bubble version you used before and apply the patch; then %s copies it in again with a record. Reset discards every sandbox change you have not exported.\n", strings.Join(missing, ", "), strings.Join(resets, " or "))
}

func refuseUnfinishedWorkspace(vmName string, cfg config.Config) error {
	unfinished, err := workspaceCopyUnfinished(vmName, cfg)
	if err != nil {
		return err
	}
	if unfinished {
		return errors.New("bubble: error: the last copy of the host project into the sandbox workspace did not finish, so files may be missing from it — run `bubble shell`, or `bubble run` without --no-sync, to copy the project in again, then re-run")
	}
	return nil
}

func reimportWorkspace(vmName string, cfg config.Config, projectDir string) error {
	return withWorkspaceLock(cfg, func(lock workspaceLock) error {
		if err := refuseCopyOverLiveWork(vmName, cfg, syncRefusalPrefix); err != nil {
			return err
		}
		return populateWorkspace(lock, vmName, cfg, projectDir)
	})
}

func checkCopyPrerequisites(vmName string, cfg config.Config, projectDir string) error {
	if err := copyrecord.CheckGit(); err != nil {
		return err
	}
	if _, err := readBubbleIgnore(projectDir); err != nil {
		return err
	}
	if _, _, err := readRunUserIDs(cfg); err != nil {
		return err
	}
	_, err := stageSSHConfig(cfg, vmName)
	return err
}

func populateWorkspace(lock workspaceLock, vmName string, cfg config.Config, projectDir string) error {
	if err := checkCopyPrerequisites(vmName, cfg, projectDir); err != nil {
		return err
	}
	if err := clearWorkspaceSyncSentinel(vmName, cfg); err != nil {
		return err
	}
	hostHEAD, headErr := hostGitHEAD(projectDir)
	if err := syncWorkspace(lock, vmName, cfg, projectDir); err != nil {
		return err
	}
	if headErr == nil {
		if err := recordWorkspaceCommit(vmName, cfg, hostHEAD); err != nil {
			slog.Debug("could not record the copied host commit", "err", err)
		}
	}
	return writeWorkspaceSyncSentinel(vmName, cfg)
}

func guardAgainstLiveCatchUpClobber(vmName string, cfg config.Config) error {
	return refuseCopyOverLiveWork(vmName, cfg, catchUpRefusalPrefix)
}

func refuseCopyOverLiveWork(vmName string, cfg config.Config, prefix string) error {
	for _, predicate := range livenessPredicates {
		live, err := predicate.live(vmName, cfg)
		if err != nil {
			return err
		}
		if live {
			return errors.New(prefix + predicate.catchUpRemedy)
		}
	}
	return nil
}

func announceCatchUpPopulate(w io.Writer) {
	fmt.Fprintln(w, "bubble: warning: re-populating this sandbox's workspace from the host one time, because no completed copy is recorded for it (it was created by an older bubble, or the last copy was interrupted) — anything in the workspace that is not in the host project is discarded; after this entry the workspace persists across sessions.")
}

func guardAgainstNonDirectoryWorkspace(state workspaceState, workspaceDest string) error {
	if state != workspaceNotADir {
		return nil
	}
	return fmt.Errorf("bubble: error: the sandbox workspace path %s exists but is not a directory. Remove it inside the sandbox and re-run", workspaceDest)
}

func ensureWorkspacePopulated(vmName string, cfg config.Config, projectDir string) error {
	workspaceDest, err := workspaceDestFor(vmName, cfg)
	if err != nil {
		return err
	}

	state, err := probeWorkspaceState(vmName, cfg, workspaceDest)
	if err != nil {
		return err
	}
	if err := guardAgainstNonDirectoryWorkspace(state, workspaceDest); err != nil {
		return err
	}

	needsPopulate := state == workspaceAbsent
	if !needsPopulate {
		marked, markedErr := workspaceSyncSentinelPresent(vmName, cfg)
		if markedErr != nil {
			return markedErr
		}
		needsPopulate = !marked
	}

	if needsPopulate {
		return withWorkspaceLock(cfg, func(lock workspaceLock) error {
			return populateUnderWorkspaceLock(lock, vmName, cfg, projectDir, workspaceDest)
		})
	}
	noteMovedHostCommit(workspaceNoticeWriter, vmName, cfg, projectDir)
	return repairRootOwnedWorkspaceFiles(vmName, cfg, workspaceDest)
}

func populateUnderWorkspaceLock(lock workspaceLock, vmName string, cfg config.Config, projectDir, workspaceDest string) error {
	state, err := probeWorkspaceState(vmName, cfg, workspaceDest)
	if err != nil {
		return err
	}
	if err := guardAgainstNonDirectoryWorkspace(state, workspaceDest); err != nil {
		return err
	}

	if state == workspaceAbsent {
		return populateWorkspace(lock, vmName, cfg, projectDir)
	}

	marked, err := workspaceSyncSentinelPresent(vmName, cfg)
	if err != nil {
		return err
	}
	if marked {
		return repairRootOwnedWorkspaceFiles(vmName, cfg, workspaceDest)
	}
	if state == workspaceEmpty {
		return populateWorkspace(lock, vmName, cfg, projectDir)
	}

	if err := guardAgainstLiveCatchUpClobber(vmName, cfg); err != nil {
		return err
	}
	announceCatchUpPopulate(workspaceNoticeWriter)
	return populateWorkspace(lock, vmName, cfg, projectDir)
}

func WorkspaceState(vmName string, cfg config.Config) (string, error) {
	workspaceDest, err := workspaceDestFor(vmName, cfg)
	if err != nil {
		return "", err
	}

	state, err := probeWorkspaceState(vmName, cfg, workspaceDest)
	if err != nil {
		return "", err
	}
	if state != workspacePopulated {
		return string(state), nil
	}

	marked, err := workspaceSyncSentinelPresent(vmName, cfg)
	if err != nil || marked {
		return workspaceReadoutPopulated, nil
	}
	return workspaceReadoutPendingReimport, nil
}

func shellImageExists(vmName string, cfg config.Config) (bool, error) {
	out, err := runShellExec(vmName, "sudo", "nerdctl", "image", "inspect", imageTagFor(vmName, cfg))
	if err == nil {
		return true, nil
	}
	msg := strings.ToLower(string(out))
	if !strings.Contains(msg, "no such object") && !strings.Contains(msg, "no such image") && !strings.Contains(msg, "not found") {
		return false, subprocess.WrapExitError("Failed to check bubble-agent image", out, err)
	}
	return false, nil
}

func ensureShellImage(vmName string, cfg config.Config) error {
	exists, err := shellImageExists(vmName, cfg)
	if err != nil || exists {
		return err
	}

	release, err := acquireBuildLock(cfg)
	if err != nil {
		return err
	}
	defer release()
	unfinished, err := buildUnfinished(cfg)
	if err != nil {
		return fmt.Errorf("bubble: error: could not check whether the last image build finished: %w", err)
	}
	if !unfinished {
		if exists, err = shellImageExists(vmName, cfg); err != nil || exists {
			return err
		}
	}

	fmt.Fprintln(os.Stderr, "bubble: building sandbox image (this can take a few minutes on first run or after the image was removed; no output appears until it finishes)...")

	if buildErr := runBuildImage(vmName, cfg); buildErr != nil {
		return buildErr
	}

	fmt.Fprintln(os.Stderr, "bubble: sandbox image ready.")

	return nil
}

func sessionNetwork(vmName string, cfg config.Config, explicit string) (string, config.Config, error) {
	if !cfg.LimitSites {
		name, err := resolveShellNetwork(vmName, cfg, explicit)
		if err == nil {
			cfg.SandboxMAC = watchSandbox(vmName, cfg, explicit)
		}
		return name, cfg, err
	}
	if explicit != "" {
		return "", cfg, errors.New("bubble: error: this workspace has allow:, which does not work together with --network; leave out --network, or remove allow:")
	}
	var name string
	err := withWorkspaceLock(cfg, func(workspaceLock) (err error) {
		name, cfg.SiteProxy, err = network.Limit(Guest(vmName), cfg)
		return err
	})
	if _, locked := errors.AsType[*workspaceLockedError](err); locked {
		err = errors.New("bubble: error: another bubble command is still setting up the network for allow:, or is copying files of this project. The first setup installs a proxy and can take a few minutes; wait for it to finish and try again")
	}
	return name, cfg, err
}

const networkLogSwitch = "BUBBLE_NETWORK_LOG"

var watchSandbox = func(vmName string, cfg config.Config, explicit string) string {
	switch value := os.Getenv(networkLogSwitch); value {
	case "off":
		return ""
	case "", "on":
	default:
		fmt.Fprintf(warnSink, "bubble: warning: unknown %s %q, so connections are logged; use off to turn the log off\n", networkLogSwitch, value)
	}
	mac, err := watchOnBridge(vmName, cfg, explicit)
	if err != nil {
		fmt.Fprintf(warnSink, "bubble: warning: the connections of this session are not logged: %s\n", readout.Inline(strings.TrimPrefix(err.Error(), "bubble: error: ")))
	}
	return mac
}

func watchOnBridge(vmName string, cfg config.Config, explicit string) (string, error) {
	if explicit != "" {
		bridge, err := network.IsBridge(Guest(vmName), explicit)
		if err != nil {
			return "", err
		}
		if !bridge {
			return "", fmt.Errorf("network %s is not a bridge network", explicit)
		}
	}
	return network.Watch(Guest(vmName), cfg)
}

func resolveShellNetwork(vmName string, cfg config.Config, explicit string) (string, error) {
	if explicit != "" {
		if err := network.Ensure(Guest(vmName), explicit); err != nil {
			return "", err
		}
		return explicit, nil
	}

	name := network.ComposeNetwork(cfg.Name)
	exists, err := network.Exists(Guest(vmName), name)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", nil
	}
	if err := network.EnsureLoopback(Guest(vmName), name); err != nil {
		return "", err
	}
	return name, nil
}

func announceNetworkAttach(w io.Writer, networkName string) {
	if networkName == "" {
		return
	}
	fmt.Fprintln(w, "→ attached to network "+networkName)
}

const networkProbeScript = `if ip link show lo 2>/dev/null | grep -q 'LOOPBACK,UP'; then exit 0; fi
echo LOOPBACK_DOWN
exit 1`

func parseNetworkProbeFailures(out []byte) []string {
	known := []string{"LOOPBACK_DOWN"}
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

func networkProbeChecklistError(networkName string, failures []string) error {
	fail := map[string]bool{}
	for _, f := range failures {
		fail[f] = true
	}

	var b strings.Builder
	fmt.Fprintf(&b, "bubble: error: network %q is not usable inside the sandbox. Fix it so that:\n", networkName)
	if fail["LOOPBACK_DOWN"] {
		fmt.Fprintf(&b, "  - network %q must be loopback-patched — an unpatched network comes up with its loopback device down inside a runsc container\n", networkName)
		fmt.Fprintf(&b, "  - re-create the network so the loopback CNI patch is applied (re-run bubble shell, or bring the stack up with bubble compose up)\n")
	}
	fmt.Fprintf(&b, "verify peers are up with TCP-by-name checks (nc -z <host> <port>, pg_isready), not ICMP or DNS-name tools.")
	return fmt.Errorf("%s", b.String())
}

var probeNetworkReachable = func(vmName string, cfg config.Config, networkName string) error {
	out, err := runShellExec(vmName, "sudo", "nerdctl", "run", "--rm", "--runtime", sandboxRuntime, "--network", networkName, imageTagFor(vmName, cfg), "sh", "-lc", networkProbeScript)
	if err == nil {
		return nil
	}
	failures := parseNetworkProbeFailures(out)
	if len(failures) == 0 {
		return subprocess.WrapExitError("Failed to probe sandbox network reachability", out, err)
	}
	return networkProbeChecklistError(networkName, failures)
}

const runRefusal = "bubble: error: another bubble session, run, reset or compose start is already using this directory's sandbox workspace — wait for it to finish or exit it first"

func guardAgainstConcurrentRun(vmName string, cfg config.Config) error {
	live, err := liveSessionForProject(vmName, cfg)
	if err != nil {
		return err
	}
	if live {
		return fmt.Errorf("bubble: error: a bubble session or run is already live in this directory, and a run needs the workspace to itself — wait for it to finish or exit it first. If nothing should be running, a killed run may have left its container behind: list it with `limactl shell %s -- sudo nerdctl ps --filter label=bubble.session=%s`", vmName, cfg.Name)
	}
	return nil
}

func EnterShell(vmName string, cfg config.Config, projectDir string, networkName string) error {
	if err := ensureShellImage(vmName, cfg); err != nil {
		return err
	}

	session, cfg, err := joinSessionWithRepos(vmName, cfg)
	if err != nil {
		return err
	}
	defer session.release()

	if err := ensureWorkspacePopulated(vmName, cfg, projectDir); err != nil {
		return err
	}
	warnMissingCopyRecords(workspaceNoticeWriter, cfg)

	resolvedNet, cfg, err := sessionNetwork(vmName, cfg, networkName)
	if err != nil {
		return err
	}

	if resolvedNet != "" {
		if err := probeNetworkReachable(vmName, cfg, resolvedNet); err != nil {
			return err
		}
	}

	if err := runContainerShell(vmName, cfg, resolvedNet, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return containerExitError(err, "Failed to enter container shell")
	}
	return nil
}

const exitKilled = 137

func containerExitError(err error, context string) error {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := subprocess.ExitCodeOf(exitErr)
		if code == exitKilled {
			fmt.Fprintln(workspaceNoticeWriter, "bubble: note: the sandbox, or a program in it, was killed (exit 137). If it ran out of memory, run fewer things in parallel, such as fewer test workers")
		}
		return &subprocess.SilentExitError{Code: code}
	}
	if _, ok := errors.AsType[*subprocess.InterruptedError](err); ok {
		return err
	}
	if strings.HasPrefix(err.Error(), "bubble: error:") {
		return err
	}
	return subprocess.WrapExitError(context, nil, err)
}

type WorkspaceMode int

const (
	WorkspaceResume WorkspaceMode = iota
	WorkspaceSync
	WorkspaceNoSync
)

func prepareRunWorkspace(vmName string, cfg config.Config, projectDir string, mode WorkspaceMode) (config.Config, error) {
	if err := guardAgainstConcurrentRun(vmName, cfg); err != nil {
		return cfg, err
	}
	cfg, err := refreshRepos(cfg)
	if err != nil {
		return cfg, err
	}
	switch mode {
	case WorkspaceSync:
		if err := reimportWorkspace(vmName, cfg, projectDir); err != nil {
			return cfg, err
		}
		err = ensureAddedRepos(vmName, cfg, true)
	case WorkspaceNoSync:
		if err := refuseUnfinishedWorkspace(vmName, cfg); err != nil {
			return cfg, err
		}
		if err := refuseMissingAddedRepos(vmName, cfg); err != nil {
			return cfg, err
		}
		if err := checkRepoModeChanges(vmName, cfg, false); err != nil {
			return cfg, err
		}
		err = storeRepoList(cfg)
	default:
		if err := ensureWorkspacePopulated(vmName, cfg, projectDir); err != nil {
			return cfg, err
		}
		if err = prepareReposExclusive(vmName, cfg); err == nil {
			warnMissingCopyRecords(workspaceNoticeWriter, cfg)
		}
	}
	if err == nil {
		announceRepos(workspaceNoticeWriter, cfg)
	}
	return cfg, err
}

func RunCommand(vmName string, cfg config.Config, projectDir string, networkName string, command []string, mode WorkspaceMode) error {
	if len(command) == 0 {
		return fmt.Errorf("bubble: error: no command given to run")
	}

	if err := ensureShellImage(vmName, cfg); err != nil {
		return err
	}

	session, err := acquireExclusiveSession(cfg)
	if errors.Is(err, errWorkspaceInUse) {
		return errors.New(runRefusal)
	}
	if err != nil {
		return err
	}
	defer session.release()

	cfg, err = prepareRunWorkspace(vmName, cfg, projectDir, mode)
	if err != nil {
		return err
	}

	if err := session.share(); errors.Is(err, errWorkspaceInUse) {
		return errors.New(runRefusal)
	} else if err != nil {
		return err
	}

	resolvedNet, cfg, err := sessionNetwork(vmName, cfg, networkName)
	if err != nil {
		return err
	}

	if resolvedNet != "" {
		if err := probeNetworkReachable(vmName, cfg, resolvedNet); err != nil {
			return err
		}
	}

	if err := runContainerCommand(vmName, cfg, resolvedNet, command, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return containerExitError(err, "Failed to run command in sandbox")
	}
	return nil
}
