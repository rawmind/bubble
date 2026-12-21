//go:build integration

package integration

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/vm"
)

const workspaceMarkerDirName = ".bubble-populated"

const catchUpNoticeFragment = "no completed copy is recorded"

const lockContentionFragment = "is copying into or exporting from this project's sandbox workspace"

const composeWorkspaceDriftedManifest = `services:
  web:
    build: .
`

func workspaceMarkerPath(projectName string) string {
	return `"$HOME/` + workspaceMarkerDirName + `/` + projectName + `"`
}

func requireWorkspaceMarker(t *testing.T, vmName, projectName string, want bool) {
	t.Helper()
	script := `if sudo test -f ` + workspaceMarkerPath(projectName) +
		`; then echo BUBBLEMARKER""PRESENT; else echo BUBBLEMARKER""ABSENT; fi`
	out, err := vmExec(t, vmName, script)
	require.NoError(t, err, "querying the workspace marker for %s inside %s: %s", projectName, vmName, out)
	if want {
		require.Contains(t, out, "BUBBLEMARKERPRESENT",
			"the workspace must carry its completion marker, or the next entry re-imports the host tree over it; output:\n%s", out)
		return
	}
	require.Contains(t, out, "BUBBLEMARKERABSENT",
		"the workspace must carry no completion marker here; output:\n%s", out)
}

func removeWorkspaceMarker(t *testing.T, vmName, projectName string) {
	t.Helper()
	out, err := vmExec(t, vmName, `sudo rm -f `+workspaceMarkerPath(projectName))
	require.NoError(t, err, "removing the workspace marker for %s inside %s: %s", projectName, vmName, out)
}

func writeWorkspaceFile(t *testing.T, vmName, relPath, body string) {
	t.Helper()
	script := `sudo tee "$HOME/` + config.VMWorkspaceDir + `/` + relPath + `" >/dev/null <<'BUBBLEEOF'
` + body + `BUBBLEEOF`
	out, err := vmExec(t, vmName, script)
	require.NoError(t, err, "writing %s inside the workspace of %s: %s", relPath, vmName, out)
}

func TestIntegration_WorkspacePersistence(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		out, derr := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", derr, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	const (
		sandboxOnlyFile = "agent_persist_marker.txt"
		hostTrackedFile = "README-scratch.txt"
		hostLateFile    = "host_added_after_session_one.txt"
	)

	createCmd, createWant := okSignal("PERSISTCREATE")
	firstOut := enterShell(t, bin, proj,
		"printf 'written inside session one\\n' > "+sandboxOnlyFile+" && "+createCmd)
	require.Contains(t, firstOut, createWant,
		"session one must create its sandbox-only file; captured output:\n%s", firstOut)

	require.NoError(t, os.WriteFile(filepath.Join(proj, hostLateFile), []byte("added on the host between sessions\n"), 0o644))

	const movedNote = "was copied from host commit"
	require.NotContains(t, firstOut, movedNote)
	commit := exec.Command("git", "-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false",
		"commit", "-q", "--allow-empty", "-m", "host moved on")
	commit.Dir = proj
	commitOut, err := commit.CombinedOutput()
	require.NoError(t, err, string(commitOut))

	resumeCmd, resumeWant := okSignal("PERSISTRESUME")
	hostKeepCmd, hostKeepWant := okSignal("PERSISTHOSTKEEP")
	noReimposeCmd, noReimposeWant := okSignal("PERSISTNOREIMPOSE")

	secondOut := enterShell(t, bin, proj, strings.Join([]string{
		"test -f " + sandboxOnlyFile + " && " + resumeCmd,
		"test -f " + hostTrackedFile + " && " + hostKeepCmd,
		"test ! -e " + hostLateFile + " && " + noReimposeCmd,
	}, "\n"))

	require.Contains(t, secondOut, movedNote,
		"resuming a workspace copied from an older host commit must say so; captured output:\n%s", secondOut)
	require.Contains(t, secondOut, resumeWant,
		"a file created inside session one must still be there in session two — re-entry must not re-sync over the workspace; captured output:\n%s", secondOut)
	require.Contains(t, secondOut, hostKeepWant,
		"the host-tracked project files must still be present, so the test cannot pass by the workspace having been wiped; captured output:\n%s", secondOut)
	require.Contains(t, secondOut, noReimposeWant,
		"a file created on the host after session one must not be pushed into an already-populated workspace; captured output:\n%s", secondOut)
}

type liveShellSession struct {
	t      *testing.T
	cmd    *exec.Cmd
	ptmx   *os.File
	mu     sync.Mutex
	buf    bytes.Buffer
	copied chan struct{}
	waited chan error
}

func startShellSession(t *testing.T, bin, projectDir string, extraArgs ...string) *liveShellSession {
	t.Helper()

	cmd := exec.Command(bin, append([]string{"shell"}, extraArgs...)...)
	cmd.Dir = projectDir
	cmd.Env = os.Environ()

	ptmx, err := pty.Start(cmd)
	require.NoError(t, err, "starting bubble shell under a pty")

	s := &liveShellSession{
		t:      t,
		cmd:    cmd,
		ptmx:   ptmx,
		copied: make(chan struct{}),
		waited: make(chan error, 1),
	}

	go func() {
		chunk := make([]byte, 4096)
		for {
			n, readErr := ptmx.Read(chunk)
			if n > 0 {
				s.mu.Lock()
				s.buf.Write(chunk[:n])
				s.mu.Unlock()
			}
			if readErr != nil {
				break
			}
		}
		close(s.copied)
	}()
	go func() { s.waited <- cmd.Wait() }()

	return s
}

func (s *liveShellSession) send(script string) {
	s.t.Helper()
	_, _ = io.WriteString(s.ptmx, script+"\n")
}

func (s *liveShellSession) output() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func (s *liveShellSession) waitFor(want string, timeout time.Duration) {
	s.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(s.output(), want) {
			return
		}
		select {
		case err := <-s.waited:
			s.waited <- err
			if strings.Contains(s.output(), want) {
				return
			}
			s.t.Fatalf("bubble shell exited (%v) before printing %q; captured output:\n%s", err, want, s.output())
		case <-time.After(500 * time.Millisecond):
		}
	}
	s.t.Fatalf("timed out after %s waiting for %q; captured output:\n%s", timeout, want, s.output())
}

func (s *liveShellSession) close() string {
	s.t.Helper()
	_, _ = io.WriteString(s.ptmx, "exit\n")
	select {
	case <-s.waited:
	case <-time.After(shellTimeout):
		_ = s.cmd.Process.Kill()
	}
	_ = s.ptmx.Close()
	<-s.copied
	return s.output()
}

func TestIntegration_ConcurrentShells(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		out, derr := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", derr, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	warmCmd, warmWant := okSignal("CONCURRENTWARM")
	warmOut := enterShell(t, bin, proj, warmCmd)
	require.Contains(t, warmOut, warmWant,
		"the warm-up entry must reach a container; captured output:\n%s", warmOut)
	requireWorkspaceMarker(t, name, name, true)

	const sharedFile = "concurrent_shared_marker.txt"

	firstCmd, firstWant := okSignal("CONCURRENTONE")
	first := startShellSession(t, bin, proj)
	t.Cleanup(func() { t.Logf("session one transcript: %s", strings.TrimSpace(first.close())) })
	first.send("printf 'from session one\\n' > " + sharedFile + " && " + firstCmd)
	first.waitFor(firstWant, shellTimeout)

	secondCmd, secondWant := okSignal("CONCURRENTTWO")
	second := startShellSession(t, bin, proj)
	t.Cleanup(func() { t.Logf("session two transcript: %s", strings.TrimSpace(second.close())) })
	second.send(secondCmd)
	second.waitFor(secondWant, shellTimeout)

	sharedCmd, sharedWant := okSignal("CONCURRENTSHARED")
	second.send("test -f " + sharedFile + " && " + sharedCmd)
	second.waitFor(sharedWant, shellTimeout)

	require.Contains(t, first.output(), firstWant,
		"session one must still be live and must have reached a container; captured output:\n%s", first.output())
	require.Contains(t, second.output(), secondWant,
		"a second shell into the same sandbox must start while the first is live; captured output:\n%s", second.output())
	require.Contains(t, second.output(), sharedWant,
		"both sessions must see one workspace — a file written in session one must be visible from session two; captured output:\n%s", second.output())

	for label, out := range map[string]string{"session one": first.output(), "session two": second.output()} {
		require.NotContains(t, out, lockContentionFragment,
			"%s must not have waited on the workspace lock — a marked workspace is resumed, never copied over; captured output:\n%s", label, out)
		require.NotContains(t, out, catchUpNoticeFragment,
			"%s must not have triggered the one-time upgrade population; captured output:\n%s", label, out)
	}

	blockedOut, blockedErrOut, blockedErr := runBubbleSplit(t, bin, proj, "reset", "--force")
	require.Error(t, blockedErr,
		"reset must refuse while a session for this directory is live; stdout:\n%s\nstderr:\n%s", blockedOut, blockedErrOut)
	require.Contains(t, blockedOut+blockedErrOut, "wait for it to finish or exit it first",
		"the refusal must tell the user to exit the live session; stdout:\n%s\nstderr:\n%s", blockedOut, blockedErrOut)
}

func TestIntegration_LegacyCatchUpPopulate(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		out, derr := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", derr, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	const (
		preUpgradeFile = "agent_pre_upgrade_marker.txt"
		catchUpFile    = "agent_catch_up_marker.txt"
	)

	seedCmd, seedWant := okSignal("LEGACYSEED")
	seedOut := enterShell(t, bin, proj,
		"printf 'written before the simulated upgrade\\n' > "+preUpgradeFile+" && "+seedCmd)
	require.Contains(t, seedOut, seedWant,
		"the seeding session must create its sandbox-only file; captured output:\n%s", seedOut)
	requireWorkspaceMarker(t, name, name, true)

	removeWorkspaceMarker(t, name, name)
	requireWorkspaceMarker(t, name, name, false)

	catchUpCmd, catchUpWant := okSignal("LEGACYCATCHUP")
	goneCmd, goneWant := okSignal("LEGACYGONE")
	catchUpOut := enterShell(t, bin, proj, strings.Join([]string{
		"test ! -e " + preUpgradeFile + " && " + goneCmd,
		"printf 'written during the catch-up entry\\n' > " + catchUpFile + " && " + catchUpCmd,
	}, "\n"))

	require.Contains(t, catchUpOut, catchUpNoticeFragment,
		"the one-time re-population must announce itself before it deletes anything; captured output:\n%s", catchUpOut)
	require.Contains(t, catchUpOut, goneWant,
		"the catch-up entry must actually re-import the host tree, discarding the pre-upgrade sandbox-only file; captured output:\n%s", catchUpOut)
	require.Contains(t, catchUpOut, catchUpWant,
		"the catch-up entry must still reach a working shell; captured output:\n%s", catchUpOut)
	requireWorkspaceMarker(t, name, name, true)

	survivesCmd, survivesWant := okSignal("LEGACYSURVIVES")
	afterOut := enterShell(t, bin, proj, "test -f "+catchUpFile+" && "+survivesCmd)
	require.NotContains(t, afterOut, catchUpNoticeFragment,
		"the upgrade population happens exactly once — a second notice means the marker did not stick; captured output:\n%s", afterOut)
	require.Contains(t, afterOut, survivesWant,
		"after the one-time population the workspace must persist like any other; captured output:\n%s", afterOut)
}

func TestIntegration_ComposeRefusesDriftedWorkspaceFile(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)
	require.NoError(t, os.WriteFile(filepath.Join(proj, "compose.yaml"), []byte(composeManifest), 0o644))

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		downOut, downErr := runBubble(t, bin, proj, "compose", "down")
		t.Logf("teardown: bubble compose down (%v): %s", downErr, strings.TrimSpace(downOut))
		out, derr := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", derr, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	upOut, upErr := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up")
	require.NoError(t, upErr, "the stack must come up from the clean workspace copy: %s", upOut)

	downOut, downErr := runBubble(t, bin, proj, "compose", "down")
	require.NoError(t, downErr, "bringing the stack down before editing the workspace copy: %s", downOut)

	writeWorkspaceFile(t, name, "compose.yaml", composeWorkspaceDriftedManifest)

	refusedOut, refusedErr := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up")
	require.Error(t, refusedErr,
		"a workspace compose file bubble has not checked must not run; output:\n%s", refusedOut)
	require.Contains(t, refusedOut, "differs between the host project and the sandbox workspace",
		"the refusal must say the two files differ; output:\n%s", refusedOut)
	require.Contains(t, refusedOut, config.VMWorkspaceDir,
		"the refusal must name the workspace file; output:\n%s", refusedOut)

	hostBytes, readErr := os.ReadFile(filepath.Join(proj, "compose.yaml"))
	require.NoError(t, readErr)
	require.Equal(t, composeManifest, string(hostBytes),
		"the host compose file must be untouched — the divergence is the whole point of the check")

	writeWorkspaceFile(t, name, "compose.yaml", composeManifest)

	restoredOut, restoredErr := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up")
	require.NoError(t, restoredErr,
		"once the two files match again the stack must come up: %s", restoredOut)
}

const composeHardenedManifest = `services:
  web:
    image: nginx:alpine
    volumes:
      - ./data:/data
      - webcache:/var/cache/nginx
volumes:
  webcache:
`

func TestIntegration_ComposeServicesAreConfined(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)
	require.NoError(t, os.Mkdir(filepath.Join(proj, "data"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(proj, "data", "hello.txt"), []byte("hello\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(proj, "compose.yaml"), []byte(composeHardenedManifest), 0o644))

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		out, derr := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", derr, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	up := func(wantErr string) {
		t.Helper()
		out, err := runBubbleTimeout(t, bin, proj, shellTimeout, "compose", "up")
		if wantErr == "" {
			require.NoError(t, err, out)
			return
		}
		require.Error(t, err, out)
		require.Contains(t, out, wantErr)
	}
	down := func() {
		t.Helper()
		out, err := runBubble(t, bin, proj, "compose", "down")
		require.NoError(t, err, out)
	}
	inWeb := func(script string) string {
		t.Helper()
		out, err := vmExec(t, name, "sudo nerdctl exec $(sudo nerdctl ps -q --filter label=com.docker.compose.service=web) sh -c '"+script+"'")
		require.NoError(t, err, out)
		return out
	}

	up("")
	require.Contains(t, inWeb("cat /proc/version"), "gvisor")
	require.Contains(t, inWeb("cat /proc/self/status"), "NoNewPrivs:\t1")
	require.Contains(t, inWeb("cat /data/hello.txt"), "hello")
	left, err := vmExec(t, name, "sudo ls -A /run/bubble")
	require.NoError(t, err, left)
	require.NotContains(t, left, "compose-", "staged files must be removed")
	down()

	workspace := "$HOME/" + config.VMWorkspaceDir
	out, err := vmExec(t, name, "sudo mv "+workspace+"/data "+workspace+"/data.real && sudo ln -s /etc "+workspace+"/data")
	require.NoError(t, err, out)
	up("leads outside the workspace")
	out, err = vmExec(t, name, "sudo rm "+workspace+"/data && sudo mv "+workspace+"/data.real "+workspace+"/data && sudo ln -s /etc/environment "+workspace+"/.env")
	require.NoError(t, err, out)
	up(".env")
	out, err = vmExec(t, name, "sudo rm "+workspace+"/.env")
	require.NoError(t, err, out)

	up("")
	edited := strings.Replace(composeHardenedManifest, "image: nginx:alpine\n", "image: nginx:alpine\n    environment: {EDITED: \"yes\"}\n", 1)
	require.NoError(t, os.WriteFile(filepath.Join(proj, "compose.yaml"), []byte(edited), 0o644))
	writeWorkspaceFile(t, name, "compose.yaml", edited)
	up("")
	require.Contains(t, inWeb("env"), "EDITED=yes", "editing a running service must replace its container")
	down()
	up("")
	composeProject := strings.TrimSuffix(vm.ProjectNetworkName(name), "_default")
	out, err = vmExec(t, name, "sudo nerdctl rm -f $(sudo nerdctl ps -q --filter label=com.docker.compose.service=web)")
	require.NoError(t, err, out)
	out, err = vmExec(t, name, "sudo nerdctl compose -p "+composeProject+" -f "+workspace+"/compose.yaml --project-directory "+workspace+" up -d")
	require.NoError(t, err, out)
	require.NotContains(t, inWeb("cat /proc/version"), "gvisor")
	up("")
	require.Contains(t, inWeb("cat /proc/version"), "gvisor", "a container an older bubble started must be replaced")

	out, err = vmExec(t, name, "sudo nerdctl volume create --label com.docker.compose.project=other other_data")
	require.NoError(t, err, out)
	writeWorkspaceFile(t, name, "compose.yaml", "broken: [\n")
	for _, args := range [][]string{{"ps"}, {"logs", "web"}, {"restart", "web"}} {
		out, err = runBubble(t, bin, proj, append([]string{"compose"}, args...)...)
		require.NoError(t, err, "compose %v must not depend on the workspace file: %s", args, out)
	}
	out, err = runBubble(t, bin, proj, "compose", "down", "-v")
	require.NoError(t, err, out)
	left, err = vmExec(t, name, "sudo nerdctl ps -aq; sudo nerdctl volume ls -q; sudo ls -A /run/bubble")
	require.NoError(t, err, left)
	require.NotContains(t, left, "webcache")
	require.NotContains(t, left, "compose-")
	require.Contains(t, left, "other_data", "another project's volume must survive")
}

func TestIntegration_SharedWorkspacePersistence(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	projA := scratchProject(t)
	projB := scratchProject(t)

	nameA, err := naming.NameWithPostfix(projA)
	require.NoError(t, err)
	cfgA, err := config.New(nameA)
	require.NoError(t, err)

	nameB, err := naming.NameWithPostfix(projB)
	require.NoError(t, err)
	cfgB, err := config.New(nameB)
	require.NoError(t, err)

	require.NotEqual(t, nameA, nameB, "two scratch projects must derive distinct sandbox names")

	t.Cleanup(func() {
		destroySharedBestEffort(t, bin, projA)
		_ = os.RemoveAll(cfgA.OutputDir())
		_ = os.RemoveAll(cfgB.OutputDir())
		_ = os.RemoveAll(cfgA.SandboxDir)
		_ = os.RemoveAll(cfgB.SandboxDir)
	})

	const (
		fileA = "agent_shared_marker_a.txt"
		fileB = "agent_shared_marker_b.txt"
	)

	createACmd, createAWant := okSignal("SHAREDCREATEA")
	createAOut := enterSharedShell(t, bin, projA,
		"printf 'project a\\n' > "+fileA+" && "+createACmd)
	require.Contains(t, createAOut, createAWant,
		"project A must bind to the shared VM and create its marker; captured output:\n%s", createAOut)

	createBCmd, createBWant := okSignal("SHAREDCREATEB")
	createBOut := enterSharedShell(t, bin, projB,
		"printf 'project b\\n' > "+fileB+" && "+createBCmd)
	require.Contains(t, createBOut, createBWant,
		"project B must bind to the same shared VM and create its own marker; captured output:\n%s", createBOut)

	resumeACmd, resumeAWant := okSignal("SHAREDRESUMEA")
	isolatedACmd, isolatedAWant := okSignal("SHAREDISOLATEDA")
	resumeAOut := enterSharedShell(t, bin, projA, strings.Join([]string{
		"test -f " + fileA + " && " + resumeACmd,
		"test ! -e " + fileB + " && " + isolatedACmd,
	}, "\n"))
	require.Contains(t, resumeAOut, resumeAWant,
		"project A's workspace must persist inside the shared VM; captured output:\n%s", resumeAOut)
	require.Contains(t, resumeAOut, isolatedAWant,
		"project A must not see project B's file — the workspaces are sibling subdirectories; captured output:\n%s", resumeAOut)

	resumeBCmd, resumeBWant := okSignal("SHAREDRESUMEB")
	resumeBOut := enterSharedShell(t, bin, projB, "test -f "+fileB+" && "+resumeBCmd)
	require.Contains(t, resumeBOut, resumeBWant,
		"project B's workspace must persist inside the shared VM; captured output:\n%s", resumeBOut)

	requireWorkspaceMarker(t, vm.SharedVMName, nameA, true)
	requireWorkspaceMarker(t, vm.SharedVMName, nameB, true)

	resetOut, resetErr := runBubbleTimeout(t, bin, projA, shellTimeout, "reset", "--force")
	require.NoError(t, resetErr, "bubble reset --force must succeed for a shared-bound project: %s", resetOut)

	requireWorkspaceMarker(t, vm.SharedVMName, nameA, true)
	requireWorkspaceMarker(t, vm.SharedVMName, nameB, true)

	goneACmd, goneAWant := okSignal("SHAREDGONEA")
	afterAOut := enterSharedShell(t, bin, projA, "test ! -e "+fileA+" && "+goneACmd)
	require.Contains(t, afterAOut, goneAWant,
		"reset must clear project A's shared-VM workspace; captured output:\n%s", afterAOut)

	untouchedBCmd, untouchedBWant := okSignal("SHAREDUNTOUCHEDB")
	afterBOut := enterSharedShell(t, bin, projB, "test -f "+fileB+" && "+untouchedBCmd)
	require.Contains(t, afterBOut, untouchedBWant,
		"resetting project A must leave project B's workspace untouched; captured output:\n%s", afterBOut)
	require.NotContains(t, afterBOut, catchUpNoticeFragment,
		"project B's entry after project A's reset must not re-populate — its marker was never project A's to clear; captured output:\n%s", afterBOut)
}

func TestIntegration_WorkspaceReset(t *testing.T) {
	requireRealVM(t)

	bin := buildBinary(t)
	proj := scratchProject(t)

	name, err := naming.NameWithPostfix(proj)
	require.NoError(t, err)
	cfg, err := config.New(name)
	require.NoError(t, err)

	t.Cleanup(func() {
		out, derr := runBubble(t, bin, proj, "destroy")
		t.Logf("teardown: bubble destroy (%v): %s", derr, strings.TrimSpace(out))
		_ = os.RemoveAll(cfg.OutputDir())
		_ = os.RemoveAll(cfg.SandboxDir)
	})

	const (
		sandboxOnlyFile = "agent_reset_marker.txt"
		hostTrackedFile = "README-scratch.txt"
	)

	createCmd, createWant := okSignal("RESETCREATE")
	firstOut := enterShell(t, bin, proj,
		"printf 'written inside the session\\n' > "+sandboxOnlyFile+" && "+createCmd)
	require.Contains(t, firstOut, createWant,
		"the first session must create its sandbox-only file; captured output:\n%s", firstOut)

	refuseOut, refuseErrOut, refuseErr := runBubbleSplit(t, bin, proj, "reset")
	require.Error(t, refuseErr,
		"a bare reset with no terminal to confirm on must exit non-zero; stdout:\n%s\nstderr:\n%s", refuseOut, refuseErrOut)
	require.Contains(t, refuseErrOut, "--force",
		"the refusal must point at the force flag; stderr:\n%s", refuseErrOut)

	survivedCmd, survivedWant := okSignal("RESETSURVIVED")
	survivedOut := enterShell(t, bin, proj, "test -f "+sandboxOnlyFile+" && "+survivedCmd)
	require.Contains(t, survivedOut, survivedWant,
		"the refused reset must have destroyed nothing; captured output:\n%s", survivedOut)

	resetOut, resetErr := runBubbleTimeout(t, bin, proj, shellTimeout, "reset", "--force")
	require.NoError(t, resetErr, "bubble reset --force must succeed: %s", resetOut)

	requireWorkspaceMarker(t, name, name, true)

	goneCmd, goneWant := okSignal("RESETGONE")
	hostKeepCmd, hostKeepWant := okSignal("RESETHOSTKEEP")
	afterCreateCmd, afterCreateWant := okSignal("RESETAFTERCREATE")
	const postResetFile = "agent_after_reset_marker.txt"

	afterOut := enterShell(t, bin, proj, strings.Join([]string{
		"test ! -e " + sandboxOnlyFile + " && " + goneCmd,
		"test -f " + hostTrackedFile + " && " + hostKeepCmd,
		"printf 'written after the reset\\n' > " + postResetFile + " && " + afterCreateCmd,
	}, "\n"))

	require.Contains(t, afterOut, goneWant,
		"reset must clear sandbox-only files so the workspace matches a fresh sync; captured output:\n%s", afterOut)
	require.Contains(t, afterOut, hostKeepWant,
		"reset must re-copy the host project, so host-tracked files must be back; captured output:\n%s", afterOut)
	require.Contains(t, afterOut, afterCreateWant,
		"the entry after a reset must be able to write into the workspace; captured output:\n%s", afterOut)
	require.NotContains(t, afterOut, catchUpNoticeFragment,
		"the entry after a reset must not announce a one-time re-population — the reset already left the workspace marked; captured output:\n%s", afterOut)

	survivesCmd, survivesWant := okSignal("RESETPOSTSURVIVES")
	thirdOut := enterShell(t, bin, proj, "test -f "+postResetFile+" && "+survivesCmd)
	require.Contains(t, thirdOut, survivesWant,
		"a file created after the reset must survive the next entry — an unmarked post-reset workspace is re-imported over; captured output:\n%s", thirdOut)
	requireWorkspaceMarker(t, name, name, true)
}
