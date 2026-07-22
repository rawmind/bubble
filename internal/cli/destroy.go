package cli

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"bubble/internal/logging"
	"bubble/internal/naming"
	"bubble/internal/vm"
)

var destroyCmd = &cobra.Command{
	Use:   "destroy",
	Short: "Destroy the agent's sandbox and all its changes",
	Long:  `Destroy the agent's changes and remove the sandbox.`,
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

		if err := logging.AttachFile(cfg.LogFilePath()); err != nil {
			slog.Warn("could not open log file", "path", cfg.LogFilePath(), "err", err)
		}

		return vm.DestroyVM(name)
	},
}
