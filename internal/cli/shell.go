package cli

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/logging"
	"bubble/internal/naming"
	"bubble/internal/preflight"
	"bubble/internal/vm"
)

var checkPreflight = preflight.Check
var newConfig = config.New
var ensureVM = vm.Ensure
var enterVMShell = vm.EnterShell

var dockerfileFlag string

func init() {
	shellCmd.Flags().StringVarP(&dockerfileFlag, "file", "f", "", "build the sandbox image from this Dockerfile instead of the embedded default")
}

var shellCmd = &cobra.Command{
	Use:   "shell",
	Short: "Create or resume the project sandbox and drop into a container shell",
	Long: `Create or resume the Lima VM + gVisor container sandbox for the current
project directory and drop into an interactive shell inside it.

The sandbox is named deterministically from the current directory's
absolute path, so re-running "bubble shell" from the same project resumes
the same sandbox.`,
	RunE: func(cmd *cobra.Command, args []string) error {

		if err := checkPreflight(); err != nil {
			return err
		}

		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("bubble: error: could not determine current directory: %w", err)
		}

		name, err := naming.NameWithPostfix(cwd)
		if err != nil {
			return err
		}

		cfg, err := newConfig(name)
		if err != nil {
			return err
		}

		if dockerfileFlag != "" {
			resolved := dockerfileFlag
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(cwd, resolved)
			}
			info, statErr := os.Stat(resolved)
			if statErr != nil {
				return fmt.Errorf("bubble: error: cannot read Dockerfile %q: %w", resolved, statErr)
			}
			if info.IsDir() {
				return fmt.Errorf("bubble: error: -f path %q is a directory, not a Dockerfile", resolved)
			}
			probe, openErr := os.Open(resolved)
			if openErr != nil {
				return fmt.Errorf("bubble: error: cannot read Dockerfile %q: %w", resolved, openErr)
			}
			probe.Close()
			cfg.DockerfilePath = resolved
		}

		if err := logging.AttachFile(cfg.LogFilePath()); err != nil {
			slog.Warn("could not open log file", "path", cfg.LogFilePath(), "err", err)
		}

		if err := ensureVM(name, cfg, cwd); err != nil {
			return err
		}

		if err := enterVMShell(name, cwd, cfg.DockerfilePath); err != nil {
			return err
		}
		return nil
	},
}
