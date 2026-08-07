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
	"bubble/internal/preset"
	"bubble/internal/vm"
)

var checkPreflight = preflight.Check
var newConfig = config.New
var ensureVM = vm.Ensure
var enterVMShell = vm.EnterShell
var perProjectVMExists = vm.InstanceExists
var resolvePresets = preset.Resolve

var dockerfileFlag string
var sharedFlag bool
var networkFlag string
var presetFlag []string

func init() {
	shellCmd.Flags().StringVarP(&dockerfileFlag, "file", "f", "", "build the sandbox image from this Dockerfile instead of the embedded default")
	// Array-valued, never slice-valued: the slice variant comma-splits, which
	// would silently mangle a value and make the marker's ", " join ambiguous.
	shellCmd.Flags().StringArrayVar(&presetFlag, "preset", nil, "select a tool preset for this sandbox (repeatable; order is install order)")
	shellCmd.Flags().BoolVar(&sharedFlag, "shared", false, "run this project inside the single global shared VM (bubble-shared) instead of a per-project VM")
	shellCmd.Flags().StringVar(&networkFlag, "network", "", "attach the sandbox container to this CNI network (created if missing); overrides the auto-joined project network")
}

var shellCmd = &cobra.Command{
	Use:   "shell",
	Short: "Create or resume the project sandbox and drop into a container shell",
	Long: `Create or resume the Lima VM + gVisor container sandbox for the current
project directory and drop into an interactive shell inside it.

The sandbox can be either a per-project VM (default) or a single global shared VM (bubble-shared) for all projects.
The --shared flag selects the shared VM.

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

		binding, hasBinding, err := config.ReadBinding(cfg)
		if err != nil {
			return err
		}

		vmName := name
		if sharedFlag {
			vmName = vm.SharedVMName
			if !hasBinding || binding.Mode == config.BindingModePerProject {
				exists, existsErr := perProjectVMExists(name)
				if existsErr != nil {
					slog.Warn("could not determine per-project VM state", "name", name, "err", existsErr)
				} else if exists {
					fmt.Fprintf(os.Stderr, "bubble: warning: this project still has a per-project VM (%s) consuming resources — remove it with `bubble destroy` if unneeded\n", name)
				}
			}
		} else if hasBinding && binding.Mode == config.BindingModeShared {
			fmt.Fprintf(os.Stderr, "bubble: this project is bound to the shared VM (%s) — re-run with `--shared` to continue there, or destroy the binding to move to a per-project VM\n", vm.SharedVMName)
			return fmt.Errorf("bubble: error: refusing to silently switch a shared-bound project to a per-project VM; re-run with --shared")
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
			// This path is written verbatim as line 4 of the image-built marker,
			// which markerLine reads back positionally. A macOS filename may
			// contain a newline, and one here would shift every reader by a line
			// — the same round-trip hazard the --preset preflight guards, through
			// a different door.
			if bad := preset.MarkerLineBreaker(resolved); bad != "" {
				return fmt.Errorf("bubble: error: -f path %q contains %s; it would forge a line boundary in the image-built marker", resolved, bad)
			}
			cfg.DockerfilePath = resolved
		}

		presets, err := resolvePresets(cwd, presetFlag)
		if err != nil {
			return err
		}
		cfg.Presets = presets

		if err := logging.AttachFile(cfg.LogFilePath()); err != nil {
			slog.Warn("could not open log file", "path", cfg.LogFilePath(), "err", err)
		}

		if err := ensureVM(vmName, cfg, cwd); err != nil {
			return err
		}

		if err := enterVMShell(vmName, cfg, cwd, networkFlag); err != nil {
			return err
		}

		if sharedFlag {
			if err := config.WriteBinding(cfg, config.Binding{VM: vm.SharedVMName, Mode: config.BindingModeShared}); err != nil {
				return err
			}
		}
		return nil
	},
}
