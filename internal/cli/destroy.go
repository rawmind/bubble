package cli

import (
	"bufio"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/logging"
	"bubble/internal/naming"
	"bubble/internal/vm"
	"bubble/internal/workspace"
)

var destroyVM = vm.DestroyVM
var destroyLeftoverVM = vm.DestroyLeftoverVM
var listLiveSessions = vm.ListLiveSessions
var destroyShared = vm.DestroyShared

var destroySharedFlag bool

func init() {
	destroyCmd.Flags().BoolVar(&destroySharedFlag, "shared", false, "destroy the single global shared VM (bubble-shared)")
	addWorkspaceFlag(destroyCmd)
	destroyCmd.MarkFlagsMutuallyExclusive("shared", "ws")
}

var destroyCmd = &cobra.Command{
	Use:   "destroy",
	Short: "Destroy the agent's sandbox and all its changes",
	Long:  `Destroy the agent's changes and remove the sandbox.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := checkPreflight(); err != nil {
			return err
		}

		cwd, err := destroyFolder(cmd)
		if err != nil {
			return err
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

		if destroySharedFlag {
			return runSharedDestroy(cmd)
		}

		binding, hasBinding, err := config.ReadBinding(cfg)
		if err != nil {
			return err
		}
		if hasBinding && binding.Mode == config.BindingModeShared {
			exists, existsErr := perProjectVMExists(name)
			if existsErr != nil {
				slog.Warn("could not determine per-project VM state", "name", name, "err", existsErr)
			} else if !exists {
				fmt.Fprintf(os.Stderr, "bubble: this project runs in the shared VM — nothing to destroy here; use `bubble destroy --shared` to remove the shared VM\n")
				return nil
			}
			if err := destroyLeftoverVM(name); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "bubble: removed this project's old per-project VM; its sandbox in the shared VM and its exports are kept\n")
			return nil
		}

		return destroyVM(name)
	},
}

func destroyFolder(cmd *cobra.Command) (string, error) {
	if cmd.Flags().Changed("ws") {
		return workspace.MainFolder(workspaceFlag)
	}
	return projectFolder(cmd)
}

func runSharedDestroy(cmd *cobra.Command) error {
	sessions, err := listLiveSessions(vm.SharedVMName)
	if err != nil {
		return err
	}
	if len(sessions) > 0 {
		fmt.Fprintf(os.Stderr, "bubble: the shared VM has %d live session(s): %s\n", len(sessions), strings.Join(sessions, ", "))
		return fmt.Errorf("bubble: error: refusing to destroy the shared VM while %d session(s) are live: %s", len(sessions), strings.Join(sessions, ", "))
	}

	if count := countSharedBoundProjects(); count > 0 {
		fmt.Fprintf(os.Stderr, "bubble: the shared VM is used by %d project(s); removing it discards all their in-VM workspaces — continue? [y/N] ", count)
		reader := bufio.NewReader(cmd.InOrStdin())
		line, _ := reader.ReadString('\n')
		if !isYes(line) {
			fmt.Fprintln(os.Stderr, "bubble: aborted; the shared VM was not destroyed")
			return nil
		}
	}

	return destroyShared(true)
}

func countSharedBoundProjects() int {
	base, err := config.BaseDir()
	if err != nil {
		return 0
	}
	entries, err := os.ReadDir(filepath.Join(base, "sandboxes"))
	if err != nil {
		return 0
	}
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		cfg, err := config.New(entry.Name())
		if err != nil {
			continue
		}
		binding, ok, err := config.ReadBinding(cfg)
		if err != nil || !ok {
			continue
		}
		if binding.Mode == config.BindingModeShared {
			count++
		}
	}
	return count
}

func isYes(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "y" || s == "yes"
}
