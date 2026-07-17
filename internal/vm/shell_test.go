package vm

import (
	"errors"
	"io"
	"os"
	"testing"

	"bubble/internal/config"

	"github.com/stretchr/testify/require"
)

func TestEnterShell_SuccessPassesThroughStdIO(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origCfg := newShellConfig
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		newShellConfig = origCfg
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("ok"), nil
	}
	newShellConfig = func(name string) (config.Config, error) {
		return config.Config{}, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	called := false
	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		called = true
		require.Equal(t, "bubble-testshell-0000000000000000", name)
		require.Equal(t, os.Stdin, stdin)
		require.Equal(t, os.Stdout, stdout)
		require.Equal(t, os.Stderr, stderr)
		return nil
	}

	err := EnterShell("bubble-testshell-0000000000000000")
	require.NoError(t, err)
	require.True(t, called)
}

func TestEnterShell_WrapsExitError(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origCfg := newShellConfig
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		newShellConfig = origCfg
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("ok"), nil
	}
	newShellConfig = func(name string) (config.Config, error) {
		return config.Config{}, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		return fakeExitError(7)
	}

	err := EnterShell("bubble-testshell-0000000000000000")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to enter container shell")
	require.Contains(t, err.Error(), "exit code 7")
}

func TestEnterShell_WrapsNonExitError(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origCfg := newShellConfig
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		newShellConfig = origCfg
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("ok"), nil
	}
	newShellConfig = func(name string) (config.Config, error) {
		return config.Config{}, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called when image inspect succeeds")
		return nil
	}

	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		return errors.New("exec boom")
	}

	err := EnterShell("bubble-testshell-0000000000000000")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to enter container shell")
	require.Contains(t, err.Error(), "exec boom")
}

func TestEnterShell_RebuildsMissingImageAndEnters(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origCfg := newShellConfig
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		newShellConfig = origCfg
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) >= 5 && args[0] == "sudo" && args[1] == "nerdctl" && args[2] == "image" && args[3] == "inspect" && args[4] == "bubble-agent" {
			return []byte("Error: no such object: bubble-agent"), fakeExitError(1)
		}
		t.Fatalf("unexpected runShellExec args: %v", args)
		return nil, nil
	}

	var builtName string
	var builtCfg config.Config
	newShellConfig = func(name string) (config.Config, error) {
		return config.Config{Name: name, SandboxDir: "/tmp/sandbox"}, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		builtName = name
		builtCfg = cfg
		return nil
	}

	called := false
	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		called = true
		return nil
	}

	err := EnterShell("bubble-testshell-0000000000000000")
	require.NoError(t, err)
	require.True(t, called)
	require.Equal(t, "bubble-testshell-0000000000000000", builtName)
	require.Equal(t, "bubble-testshell-0000000000000000", builtCfg.Name)
}

func TestEnterShell_InspectFailureNonMissingIsReturned(t *testing.T) {
	origShell := runContainerShell
	origExec := runShellExec
	origCfg := newShellConfig
	origBuild := runBuildImage
	t.Cleanup(func() {
		runContainerShell = origShell
		runShellExec = origExec
		newShellConfig = origCfg
		runBuildImage = origBuild
	})

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return []byte("permission denied"), fakeExitError(1)
	}
	newShellConfig = func(name string) (config.Config, error) {
		t.Fatal("newShellConfig must not be called for non-missing inspect errors")
		return config.Config{}, nil
	}
	runBuildImage = func(name string, cfg config.Config) error {
		t.Fatal("runBuildImage must not be called for non-missing inspect errors")
		return nil
	}
	runContainerShell = func(name string, stdin io.Reader, stdout, stderr io.Writer) error {
		t.Fatal("runContainerShell must not be called when inspect fails")
		return nil
	}

	err := EnterShell("bubble-testshell-0000000000000000")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to check bubble-agent image")
}
