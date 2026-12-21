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
	"bubble/internal/vm"
)

var composeUp = vm.ComposeUp
var composeValidateServices = vm.ValidateComposeServices
var composeDown = vm.ComposeDown
var composeLogs = vm.ComposeLogs
var composePs = vm.ComposePs
var composeRestart = vm.ComposeRestart
var composeResolveFile = vm.ResolveComposeFile
var composePreflight = vm.RunComposePreflight
var ensureVMObserving = vm.EnsureForObserver

var composeFileFlag string
var composeUpNoSync bool
var composeDownVolumes bool
var composeLogsFollow bool
var composeLogsTail int

var composeCmd = &cobra.Command{
	Use:   "compose",
	Short: "Manage the project's compose stack inside the sandbox",
}

var composeUpCmd = &cobra.Command{
	Use:   "up [service...]",
	Short: "Bring the project's compose stack up detached inside the sandbox",
	Long: `Bring the project's compose stack up detached inside the sandbox.

Every service runs under gVisor with no-new-privileges. The compose file is checked
first and refused if it uses a setting that could reach outside the sandbox, such as
privileged, cap_add, devices, network_mode, extends, include or secrets, or a
variable in volumes, env_file or ports.

A bind mount or env_file path is also refused if a symlink takes it outside the
workspace.`,
	Args: cobra.ArbitraryArgs,
	RunE: runComposeUp,
}

var composeDownCmd = &cobra.Command{
	Use:   "down",
	Short: "Tear the project's compose stack and its network down inside the sandbox",
	Args:  cobra.NoArgs,
	RunE:  runComposeDown,
}

var composeLogsCmd = &cobra.Command{
	Use:   "logs [service]",
	Short: "Stream the compose stack's logs from inside the sandbox",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runComposeLogs,
}

var composePsCmd = &cobra.Command{
	Use:   "ps",
	Short: "List the compose stack's service state inside the sandbox",
	Args:  cobra.NoArgs,
	RunE:  runComposePs,
}

var composeRestartCmd = &cobra.Command{
	Use:   "restart [service]",
	Short: "Restart one or all of the compose stack's services inside the sandbox",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runComposeRestart,
}

func init() {
	composeUpCmd.Flags().StringVarP(&composeFileFlag, "file", "f", "", "path to the compose file (overrides auto-detection)")
	composeUpCmd.Flags().BoolVar(&composeUpNoSync, "no-sync", false, "do not populate the sandbox workspace from the host or compare its compose file with the host's")
	composeDownCmd.Flags().StringVarP(&composeFileFlag, "file", "f", "", "path to the compose file (overrides auto-detection)")
	composeDownCmd.Flags().BoolVarP(&composeDownVolumes, "volumes", "v", false, "also remove named volumes declared in the compose file")
	composeLogsCmd.Flags().StringVar(&composeFileFlag, "file", "", "path to the compose file (overrides auto-detection)")
	composeLogsCmd.Flags().BoolVarP(&composeLogsFollow, "follow", "f", false, "stream new log output until interrupted")
	composeLogsCmd.Flags().IntVar(&composeLogsTail, "tail", 0, "number of trailing lines to show per service (0 shows all)")
	composePsCmd.Flags().StringVar(&composeFileFlag, "file", "", "path to the compose file (overrides auto-detection)")
	composeRestartCmd.Flags().StringVar(&composeFileFlag, "file", "", "path to the compose file (overrides auto-detection)")
	composeCmd.AddCommand(composeUpCmd)
	composeCmd.AddCommand(composeDownCmd)
	composeCmd.AddCommand(composeLogsCmd)
	composeCmd.AddCommand(composePsCmd)
	composeCmd.AddCommand(composeRestartCmd)
}

func resolveComposeVM(cfg config.Config, name string) (string, error) {
	binding, hasBinding, err := config.ReadBinding(cfg)
	if err != nil {
		return "", err
	}
	if hasBinding && binding.Mode == config.BindingModeShared {
		return vm.SharedVMName, nil
	}
	return name, nil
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

	if err := composeValidateServices(resolved, args); err != nil {
		return err
	}

	relFile, err := filepath.Rel(cwd, resolved)
	if err != nil {
		return fmt.Errorf("bubble: error: could not resolve compose file path relative to project: %w", err)
	}

	vmName, err := resolveComposeVM(cfg, name)
	if err != nil {
		return err
	}

	if err := ensureVMObserving(vmName, cfg, cwd); err != nil {
		return err
	}

	return composeUp(vmName, cfg, cwd, relFile, composeUpNoSync, args)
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

	vmName, err := resolveComposeVM(cfg, name)
	if err != nil {
		return err
	}

	if err := ensureVMObserving(vmName, cfg, cwd); err != nil {
		return err
	}

	return composeDown(vmName, cfg, cwd, relFile, composeDownVolumes)
}

func runComposeLogs(cmd *cobra.Command, args []string) error {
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

	var service string
	if len(args) == 1 {
		service = args[0]
	}

	vmName, err := resolveComposeVM(cfg, name)
	if err != nil {
		return err
	}

	if err := ensureVMObserving(vmName, cfg, cwd); err != nil {
		return err
	}

	return composeLogs(vmName, cfg, relFile, service, composeLogsFollow, composeLogsTail)
}

func runComposePs(cmd *cobra.Command, args []string) error {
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

	vmName, err := resolveComposeVM(cfg, name)
	if err != nil {
		return err
	}

	if err := ensureVMObserving(vmName, cfg, cwd); err != nil {
		return err
	}

	return composePs(vmName, cfg, relFile)
}

func runComposeRestart(cmd *cobra.Command, args []string) error {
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

	var service string
	if len(args) == 1 {
		service = args[0]
	}

	vmName, err := resolveComposeVM(cfg, name)
	if err != nil {
		return err
	}

	if err := ensureVMObserving(vmName, cfg, cwd); err != nil {
		return err
	}

	return composeRestart(vmName, cfg, relFile, service)
}
