package cli

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"bubble/internal/config"
	"bubble/internal/logging"
	"bubble/internal/naming"
	"bubble/internal/vm"
)

var resetWorkspace = vm.ResetWorkspace
var ensureExistingSandbox = vm.EnsureExisting

var stdinIsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

var resetForce bool
var resetRepoFlag string
var resetRepo = vm.ResetRepo

func init() {
	addWorkspaceFlag(resetCmd)
	resetCmd.Flags().BoolVarP(&resetForce, "force", "y", false, "skip the confirmation prompt and reset the workspace immediately")
	resetCmd.Flags().StringVar(&resetRepoFlag, "repo", "", "copy only this added repo in again from the host; the rest of the workspace is kept")
}

var resetCmd = &cobra.Command{
	Use:   "reset",
	Short: "Clear the sandbox workspace and re-copy the host project into it",
	Long: `Discard the sandbox workspace and re-copy the current host project into it.

"bubble shell", "bubble compose up" and "bubble run" without --sync resume whatever
the previous session left behind once the first copy has completed; use reset to
bring host changes in.

Everything in the sandbox workspace that is not present in the host project is
discarded, including files the agent created and edits it has not exported.
Run "bubble export" first if you want to keep any of it.

".bubbleignore" is honored exactly as it is during first-run population, and the
workspace is left owned by the sandbox run user.

The VM is selected from this project's binding, so a shared-bound project resets
its own subdirectory inside the shared VM and never touches a sibling project's.

Added repos are copied in again too. "bubble reset --repo <name>" copies only that
repo again and keeps everything else. For a read-only repo it needs no confirmation,
because a read-only repo holds no sandbox changes; for a writable one it discards
that repo's unexported changes and asks first, like a full reset.

Three kinds of live work block a reset. Each names its own remedy when it refuses:

  - a live bubble session for this directory — exit it first;
  - a running compose stack for this project — run "bubble compose down" first;
  - an in-flight "bubble export" for this project — let it finish, then re-run.

A sibling project's session, stack or export in the shared VM never blocks this
project's reset.`,
	RunE: func(cmd *cobra.Command, args []string) error {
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

		binding, hasBinding, err := config.ReadBinding(cfg)
		if err != nil {
			return err
		}

		vmName := name
		if hasBinding && binding.Mode == config.BindingModeShared {
			vmName = vm.SharedVMName
		}

		if _, hasRepos, err := config.ReadRepos(cfg); err != nil {
			return err
		} else if hasRepos {
			if err := loadRepos(&cfg, cwd, cwd, nil, ""); err != nil {
				return err
			}
		}

		if err := ensureExistingSandbox(vmName, cfg); err != nil {
			return err
		}

		reset := func(confirmed bool) error {
			return resetWorkspace(vmName, cfg, cwd, confirmed)
		}
		ws := workspaceArg(cmd)
		prompt := "bubble: this discards everything in the sandbox workspace that is not in the host project, including unexported agent changes — run `bubble export" + ws + "` first to keep them. Continue? [y/N] "
		aborted := "bubble: aborted; the sandbox workspace was not reset"
		if resetRepoFlag != "" {
			reset = func(confirmed bool) error {
				return resetRepo(vmName, cfg, resetRepoFlag, confirmed)
			}
			prompt = fmt.Sprintf("bubble: this discards everything in the sandbox copy of repo %s that is not in its host folder, including unexported agent changes — run `bubble export --repo %s%s` first to keep them. Continue? [y/N] ", resetRepoFlag, resetRepoFlag, ws)
			aborted = fmt.Sprintf("bubble: aborted; repo %s was not reset", resetRepoFlag)
		}

		if resetForce {
			return reset(true)
		}

		err = reset(false)
		if err == nil {
			return nil
		}
		if !errors.Is(err, vm.ErrResetNeedsConfirmation) {
			return err
		}

		if !stdinIsTerminal() {
			return fmt.Errorf("bubble: error: refusing to reset without a terminal to confirm on — re-run with --force (-y) if you are sure")
		}

		fmt.Fprint(cmd.ErrOrStderr(), prompt)
		reader := bufio.NewReader(cmd.InOrStdin())
		line, _ := reader.ReadString('\n')
		if !isYes(line) {
			fmt.Fprintln(cmd.ErrOrStderr(), aborted)
			return nil
		}

		return reset(true)
	},
}
