package cli

import (
	"fmt"
	"log/slog"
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
var composeDownVolumes bool
var composeLogsFollow bool
var composeLogsTail int

var composeCmd = &cobra.Command{
	Use:   "compose",
	Short: "Manage the project's compose stack inside the sandbox",
	Long: `Run the services of the project's compose file, such as a database, inside the
sandbox. You do not need Docker on the host.

Start the sandbox once with "bubble shell", leave it, then run "bubble compose up" from
the project's folder on the host. Shells opened after that reach each service by its
name, for example db:5432. A shell that was already open cannot; open a new one.

The compose file in the sandbox must be the same as the one on the host. Services need
a ready-made image: build is refused, as are settings that could reach outside the
sandbox.

-f is the compose file for "up" and "down", but means follow for "logs". Use --file to
pick the compose file for "logs", "ps" and "restart".

Examples:
  bubble compose up             # start all services
  bubble compose ps             # see what is running
  bubble compose logs -f db     # follow the log of one service
  bubble compose restart db     # restart one service
  bubble compose down           # stop them; data in named volumes is kept
  bubble compose down -v        # stop them and delete that data

Guide: https://github.com/rawmind/bubble/blob/master/docs/compose-networking.md`,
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
	Long: `Tear the project's compose stack and its network down inside the sandbox.

Data in named volumes is kept, unless you pass -v. bubble does not ask before it
deletes them.`,
	Args: cobra.NoArgs,
	RunE: runComposeDown,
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
	composeDownCmd.Flags().StringVarP(&composeFileFlag, "file", "f", "", "path to the compose file (overrides auto-detection)")
	composeDownCmd.Flags().BoolVarP(&composeDownVolumes, "volumes", "v", false, "also delete the named volumes declared in the compose file, with their data")
	composeLogsCmd.Flags().StringVar(&composeFileFlag, "file", "", "path to the compose file (overrides auto-detection)")
	composeLogsCmd.Flags().BoolVarP(&composeLogsFollow, "follow", "f", false, "stream new log output until interrupted")
	composeLogsCmd.Flags().IntVar(&composeLogsTail, "tail", 0, "number of trailing lines to show per service (0 shows all)")
	composePsCmd.Flags().StringVar(&composeFileFlag, "file", "", "path to the compose file (overrides auto-detection)")
	composeRestartCmd.Flags().StringVar(&composeFileFlag, "file", "", "path to the compose file (overrides auto-detection)")
	for _, cmd := range []*cobra.Command{composeUpCmd, composeDownCmd, composeLogsCmd, composePsCmd, composeRestartCmd} {
		addWorkspaceFlag(cmd)
	}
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

func composeFileFromCaller(cmd *cobra.Command) string {
	if composeFileFlag == "" || filepath.IsAbs(composeFileFlag) || !cmd.Flags().Changed("ws") {
		return composeFileFlag
	}
	if abs, err := filepath.Abs(composeFileFlag); err == nil {
		return abs
	}
	return composeFileFlag
}

func runComposeUp(cmd *cobra.Command, args []string) error {
	if err := checkPreflight(); err != nil {
		return err
	}

	cwd, err := projectFolder(cmd)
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

	resolved, err := composeResolveFile(cwd, composeFileFromCaller(cmd))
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

	if err := ensureVMObserving(vmName, cfg); err != nil {
		return err
	}

	return composeUp(vmName, cfg, cwd, relFile, args)
}

func runComposeDown(cmd *cobra.Command, args []string) error {
	if err := checkPreflight(); err != nil {
		return err
	}

	cwd, err := projectFolder(cmd)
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

	resolved, err := composeResolveFile(cwd, composeFileFromCaller(cmd))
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

	if err := ensureVMObserving(vmName, cfg); err != nil {
		return err
	}

	return composeDown(vmName, cfg, cwd, relFile, composeDownVolumes)
}

func runComposeLogs(cmd *cobra.Command, args []string) error {
	if err := checkPreflight(); err != nil {
		return err
	}

	cwd, err := projectFolder(cmd)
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

	resolved, err := composeResolveFile(cwd, composeFileFromCaller(cmd))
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

	if err := ensureVMObserving(vmName, cfg); err != nil {
		return err
	}

	return composeLogs(vmName, cfg, relFile, service, composeLogsFollow, composeLogsTail)
}

func runComposePs(cmd *cobra.Command, args []string) error {
	if err := checkPreflight(); err != nil {
		return err
	}

	cwd, err := projectFolder(cmd)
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

	resolved, err := composeResolveFile(cwd, composeFileFromCaller(cmd))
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

	if err := ensureVMObserving(vmName, cfg); err != nil {
		return err
	}

	return composePs(vmName, cfg, relFile)
}

func runComposeRestart(cmd *cobra.Command, args []string) error {
	if err := checkPreflight(); err != nil {
		return err
	}

	cwd, err := projectFolder(cmd)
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

	resolved, err := composeResolveFile(cwd, composeFileFromCaller(cmd))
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

	if err := ensureVMObserving(vmName, cfg); err != nil {
		return err
	}

	return composeRestart(vmName, cfg, relFile, service)
}
