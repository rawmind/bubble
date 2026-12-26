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
var runVMCommand = vm.RunCommand
var warnLegacyMount = vm.WarnLegacyOutputMount
var perProjectVMExists = vm.InstanceExists
var resolvePresets = preset.Resolve

var dockerfileFlag string
var sharedFlag bool
var networkFlag string
var presetFlag []string

func init() {
	shellCmd.Flags().StringVar(&workspaceFlag, "ws", "", workspaceFlagUsage)
	_ = shellCmd.RegisterFlagCompletionFunc("ws", completeWorkspaceNames)
	shellCmd.Flags().StringVarP(&dockerfileFlag, "file", "f", "", "build the sandbox image from this Dockerfile instead of the embedded default")
	shellCmd.Flags().StringArrayVar(&presetFlag, "preset", nil, "select a tool preset by name (current folder, then ~/.config/bubble/presets/, then built-ins) or by path (repeatable; order is install order)")
	_ = shellCmd.RegisterFlagCompletionFunc("preset", completePresetNames)
	shellCmd.Flags().BoolVar(&sharedFlag, "shared", false, "run this project inside the single global shared VM (bubble-shared) instead of a per-project VM")
	shellCmd.Flags().StringArrayVar(&withFlag, "with", nil, "add another repo to the workspace at ~/bubble/<name>: <path>[=<name>][:rw|:ro] (repeatable; remembered for later starts). Read-only unless :rw is given; :rw or :ro on a repo already added changes its mode. Read-only is not private: the agent can read and send out anything in it")
	shellCmd.Flags().StringVar(&asFlag, "as", "", "name of this project's folder under ~/bubble in the sandbox (default: the host folder's name)")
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
the same sandbox.

With --ws <name> it starts a named workspace instead, from any folder. The file
~/.config/bubble/workspaces/<name>.yaml gives its main repo, other repos and presets:

  main: ~/work/app
  presets: [claude-code]
  repos:
    - path: ~/work/lib
      writable: true

Relative paths in --with, --preset and -f still start at the current folder.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if !cmd.Flags().Changed("ws") {
			hintWorkspace()
		}

		target, err := prepareSandbox(cmd)
		if err != nil {
			return err
		}

		warnLegacyMount(target.vmName, target.cfg)

		early, err := bindSharedBeforeSession(target)
		if err != nil {
			return err
		}
		if early {
			return enterVMShell(target.vmName, target.cfg, target.cwd, networkFlag)
		}

		if err := enterVMShell(target.vmName, target.cfg, target.cwd, networkFlag); err != nil {
			return err
		}
		return recordSharedBinding(target)
	},
}

type sandboxTarget struct {
	vmName string
	cfg    config.Config
	cwd    string
	shared bool
}

func prepareSandbox(cmd *cobra.Command) (sandboxTarget, error) {
	if err := checkPreflight(); err != nil {
		return sandboxTarget{}, err
	}

	cwd, err := os.Getwd()
	if err != nil {
		return sandboxTarget{}, fmt.Errorf("bubble: error: could not determine current directory: %w", err)
	}

	req, err := newSandboxRequest(cwd, cmd.Flags().Changed("ws"))
	if err != nil {
		return sandboxTarget{}, err
	}

	name, err := naming.NameWithPostfix(req.projectDir)
	if err != nil {
		return sandboxTarget{}, err
	}

	cfg, err := newConfig(name)
	if err != nil {
		return sandboxTarget{}, err
	}

	binding, hasBinding, err := config.ReadBinding(cfg)
	if err != nil {
		return sandboxTarget{}, err
	}

	vmName := name
	if req.shared {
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
		return sandboxTarget{}, fmt.Errorf("bubble: error: refusing to silently switch a shared-bound project to a per-project VM; re-run with --shared")
	}

	if dockerfileFlag != "" {
		resolved := dockerfileFlag
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(cwd, resolved)
		}
		info, statErr := os.Stat(resolved)
		if statErr != nil {
			return sandboxTarget{}, fmt.Errorf("bubble: error: cannot read Dockerfile %q: %w", resolved, statErr)
		}
		if info.IsDir() {
			return sandboxTarget{}, fmt.Errorf("bubble: error: -f path %q is a directory, not a Dockerfile", resolved)
		}
		probe, openErr := os.Open(resolved)
		if openErr != nil {
			return sandboxTarget{}, fmt.Errorf("bubble: error: cannot read Dockerfile %q: %w", resolved, openErr)
		}
		probe.Close()
		if bad := preset.MarkerLineBreaker(resolved); bad != "" {
			return sandboxTarget{}, fmt.Errorf("bubble: error: -f path %q contains %s; it would forge a line boundary in the image-built marker", resolved, bad)
		}
		cfg.DockerfilePath = resolved
	}

	presets, err := req.presets()
	if err != nil {
		return sandboxTarget{}, req.explain(err)
	}
	cfg.Presets = presets

	if err := loadRepos(&cfg, req.projectDir, req.callerDir, req.withs, req.as); err != nil {
		return sandboxTarget{}, req.explain(err)
	}
	req.noteUnlistedRepos(cfg)

	if err := logging.AttachFile(cfg.LogFilePath()); err != nil {
		slog.Warn("could not open log file", "path", cfg.LogFilePath(), "err", err)
	}

	if err := ensureVM(vmName, cfg); err != nil {
		return sandboxTarget{}, err
	}

	return sandboxTarget{vmName: vmName, cfg: cfg, cwd: req.projectDir, shared: req.shared}, nil
}

func bindSharedBeforeSession(target sandboxTarget) (bool, error) {
	if !target.shared {
		return false, nil
	}
	exists, err := perProjectVMExists(target.cfg.Name)
	if err != nil || exists {
		return false, nil
	}
	return true, recordSharedBinding(target)
}

func recordSharedBinding(target sandboxTarget) error {
	if !target.shared {
		return nil
	}
	return config.WriteBinding(target.cfg, config.Binding{VM: vm.SharedVMName, Mode: config.BindingModeShared})
}
