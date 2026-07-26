package cli

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"bubble/internal/logging"
	"bubble/internal/naming"
	"bubble/internal/vm"
)

var composeUp = vm.ComposeUp
var composeDown = vm.ComposeDown
var composeResolveFile = vm.ResolveComposeFile
var composePreflight = vm.RunComposePreflight

var composeFileFlag string
var composeUpNoSync bool
var composeDownVolumes bool

var composeCmd = &cobra.Command{
	Use:   "compose",
	Short: "Manage the project's compose stack inside the sandbox",
}

var composeUpCmd = &cobra.Command{
	Use:   "up",
	Short: "Bring the project's compose stack up detached inside the sandbox",
	Args:  cobra.NoArgs,
	RunE:  runComposeUp,
}

var composeDownCmd = &cobra.Command{
	Use:   "down",
	Short: "Tear the project's compose stack and its network down inside the sandbox",
	Args:  cobra.NoArgs,
	RunE:  runComposeDown,
}

func init() {
	composeUpCmd.Flags().StringVarP(&composeFileFlag, "file", "f", "", "path to the compose file (overrides auto-detection)")
	composeUpCmd.Flags().BoolVar(&composeUpNoSync, "no-sync", false, "skip the workspace rsync before bringing the stack up")
	composeDownCmd.Flags().StringVarP(&composeFileFlag, "file", "f", "", "path to the compose file (overrides auto-detection)")
	composeDownCmd.Flags().BoolVarP(&composeDownVolumes, "volumes", "v", false, "also remove named volumes declared in the compose file")
	composeCmd.AddCommand(composeUpCmd)
	composeCmd.AddCommand(composeDownCmd)
}

func runComposeUp(cmd *cobra.Command, args []string) error {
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

	resolved, err := composeResolveFile(cwd, composeFileFlag)
	if err != nil {
		return err
	}

	if err := composePreflight(cwd, resolved); err != nil {
		return err
	}

	relFile, err := filepath.Rel(cwd, resolved)
	if err != nil {
		return fmt.Errorf("bubble: error: could not resolve compose file path relative to project: %w", err)
	}

	vmName := name

	if err := ensureVM(vmName, cfg, cwd); err != nil {
		return err
	}

	return composeUp(vmName, cfg, cwd, relFile, composeUpNoSync)
}

func runComposeDown(cmd *cobra.Command, args []string) error {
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

	resolved, err := composeResolveFile(cwd, composeFileFlag)
	if err != nil {
		return err
	}

	relFile, err := filepath.Rel(cwd, resolved)
	if err != nil {
		return fmt.Errorf("bubble: error: could not resolve compose file path relative to project: %w", err)
	}

	vmName := name

	if err := ensureVM(vmName, cfg, cwd); err != nil {
		return err
	}

	return composeDown(vmName, cfg, cwd, relFile, composeDownVolumes)
}
