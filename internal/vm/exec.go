package vm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"time"
)

var (
	defaultSubprocessTimeout = 8 * time.Minute
	imageBuildTimeout        = 30 * time.Minute
	limaQueryTimeout         = 30 * time.Second
	limaStartGrace           = 15 * time.Minute
	vmAnswerTimeout          = time.Minute
	vmAnswerNotice           = 15 * time.Second
	outputWaitDelay          = 2 * time.Second
)

type noAnswerError struct{ limit time.Duration }

func (e *noAnswerError) Error() string {
	return fmt.Sprintf("did not finish within %s, so bubble stopped waiting; it may still be running in the VM", e.limit)
}

func boundedCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = outputWaitDelay
	return cmd
}

func explainTimeout(ctx context.Context, limit time.Duration, err error) error {
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &noAnswerError{limit: limit}
	}
	return err
}

var setupSink io.Writer

func runStreaming(cmd *exec.Cmd, sink io.Writer) ([]byte, error) {
	var buf bytes.Buffer
	var w io.Writer = &buf
	if sink != nil {
		w = io.MultiWriter(sink, &buf)
	}
	cmd.Stdout = w
	cmd.Stderr = w
	err := cmd.Run()
	return buf.Bytes(), err
}

var runCreate = func(name string, yamlDoc []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := boundedCommand(ctx, "limactl", "create", "-y", "--name="+name, "-")
	cmd.Stdin = bytes.NewReader(yamlDoc)
	slog.Debug("exec", "argv", cmd.Args)
	out, err := runStreaming(cmd, setupSink)
	return out, explainTimeout(ctx, defaultSubprocessTimeout, err)
}

var runStart = func(name string, timeout string) ([]byte, error) {
	limaLimit, err := time.ParseDuration(timeout)
	if err != nil {
		return nil, err
	}
	limit := limaLimit + limaStartGrace
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := boundedCommand(ctx, "limactl", "start", "--timeout", timeout, name)
	slog.Debug("exec", "argv", cmd.Args)
	watch := newStartWatch(name, setupSink)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		watch.run(ctx, cancel)
	}()
	out, err := runStreaming(cmd, watch)
	err = explainTimeout(ctx, limit, err)
	cancel()
	<-watched
	var silent *noAnswerError
	switch {
	case watch.setupFailed.Load():
		return out, fmt.Errorf("the setup inside sandbox VM %s failed.%s\nCheck the network, then run `limactl delete --force %s` and run bubble again", name, setupLogTail(name), name)
	case err != nil && watch.vmIsUp.Load():
		fmt.Fprintf(warnSink, "bubble: Lima got stuck while starting sandbox VM %s, but the VM is ready, so bubble goes on without waiting for Lima.\n", name)
		return out, nil
	case errors.As(err, &silent):
		return out, fmt.Errorf("sandbox VM %s did not start within %s. %s", name, limit, stuckVMHelp(name))
	}
	return out, err
}

var probeVM = func(name string, args ...string) ([]byte, error) {
	return readWithin(vmAnswerTimeout, name, args...)
}

var readFromVM = func(name string, args ...string) ([]byte, error) {
	return readWithin(defaultSubprocessTimeout, name, args...)
}

func readWithin(limit time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := boundedCommand(ctx, "limactl", append([]string{"shell", name, "--"}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	slog.Debug("exec", "argv", cmd.Args)
	if err := explainTimeout(ctx, limit, cmd.Run()); err != nil {
		return append(stdout.Bytes(), stderr.Bytes()...), err
	}
	if stderr.Len() > 0 {
		slog.Debug("messages next to an answer from the VM", "argv", cmd.Args, "stderr", stderr.String())
	}
	return stdout.Bytes(), nil
}

var askVM = func(name string, args ...string) ([]byte, error) {
	return shellWithin(vmAnswerTimeout, name, args...)
}

func answerFromVM(name string, args ...string) ([]byte, error) {
	out, err := probeVM(name, args...)
	return out, notAnswering(name, err)
}

func queryVM(name string, args ...string) ([]byte, error) {
	out, err := askVM(name, args...)
	return out, notAnswering(name, err)
}

func notAnswering(name string, err error) error {
	var silent *noAnswerError
	if errors.As(err, &silent) {
		return fmt.Errorf("%w (%s, waited %s). %s", ErrVMNotAnswering, name, silent.limit, stuckVMHelp(name))
	}
	return err
}

func queryLima(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limaQueryTimeout)
	defer cancel()
	out, err := boundedCommand(ctx, "limactl", args...).Output()
	return out, explainTimeout(ctx, limaQueryTimeout, err)
}

var runShellExec = func(name string, args ...string) ([]byte, error) {
	return shellWithin(defaultSubprocessTimeout, name, args...)
}

var runBuildCommand = func(name string, args ...string) ([]byte, error) {
	return shellWithin(imageBuildTimeout, name, args...)
}

func shellWithin(limit time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := boundedCommand(ctx, "limactl", append([]string{"shell", name, "--"}, args...)...)
	slog.Debug("exec", "argv", cmd.Args)
	out, err := cmd.CombinedOutput()
	return out, explainTimeout(ctx, limit, err)
}

var runShellOutput = func(name string, args ...string) (stdout []byte, stderr []byte, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	fullArgs := append([]string{"shell", name, "--"}, args...)
	cmd := boundedCommand(ctx, "limactl", fullArgs...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	slog.Debug("exec", "argv", cmd.Args)
	runErr := cmd.Run()
	return outBuf.Bytes(), errBuf.Bytes(), explainTimeout(ctx, defaultSubprocessTimeout, runErr)
}

var runShellInput = func(name string, stdin []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := boundedCommand(ctx, "limactl", append([]string{"shell", name, "--"}, args...)...)
	cmd.Stdin = bytes.NewReader(stdin)
	slog.Debug("exec", "argv", cmd.Args)
	out, err := cmd.CombinedOutput()
	return out, explainTimeout(ctx, defaultSubprocessTimeout, err)
}

func buildLimaShellCmd(name string, args ...string) *exec.Cmd {
	fullArgs := append([]string{"shell", name, "--"}, args...)
	return exec.Command("limactl", fullArgs...)
}

var runShellStream = func(name string, args ...string) error {
	cmd := buildLimaShellCmd(name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	slog.Debug("exec", "argv", cmd.Args)
	return cmd.Run()
}

var runCopy = func(src, dst string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := boundedCommand(ctx, "limactl", "copy", src, dst)
	slog.Debug("exec", "argv", cmd.Args)
	out, err := cmd.CombinedOutput()
	return out, explainTimeout(ctx, defaultSubprocessTimeout, err)
}

var runRsyncPush = func(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := boundedCommand(ctx, "rsync", args...)
	cmd.Env = append(os.Environ(), "RSYNC_PROTECT_ARGS=0")
	slog.Debug("exec", "argv", cmd.Args)
	out, err := cmd.CombinedOutput()
	return out, explainTimeout(ctx, defaultSubprocessTimeout, err)
}

var runStop = func(name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := boundedCommand(ctx, "limactl", "stop", "--force", name)
	slog.Debug("exec", "argv", cmd.Args)
	out, err := cmd.CombinedOutput()
	return out, explainTimeout(ctx, defaultSubprocessTimeout, err)
}

func stopBestEffort(name string) {
	if out, err := runStop(name); err != nil {
		slog.Debug("limactl stop best-effort failed; proceeding to delete", "name", name, "err", err, "output", string(out))
	}
}

var runDestroy = func(name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSubprocessTimeout)
	defer cancel()
	cmd := boundedCommand(ctx, "limactl", "delete", "--force", name)
	slog.Debug("exec", "argv", cmd.Args)
	out, err := cmd.CombinedOutput()
	return out, explainTimeout(ctx, defaultSubprocessTimeout, err)
}
