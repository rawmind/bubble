package cli

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"

	"github.com/spf13/cobra"

	"bubble/internal/workspace"
)

func newWorkspacesEditCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "edit <name>",
		Short: "Open the file of a named workspace in your editor",
		Long: `Open ~/.config/bubble/workspaces/<name>.yaml in $EDITOR, or else $VISUAL or vi, and
check the file when the editor closes. Changes apply at the next start with --ws.

An editor with a window of its own must wait until you close the file, or the check
runs too early. For VS Code, set EDITOR="code --wait".`,
		Example: `  bubble workspaces edit acme
  EDITOR=nano bubble workspaces edit acme`,
		Args: cobra.ExactArgs(1),
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return completeWorkspaceNames(cmd, args, toComplete)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return editWorkspace(cmd, args[0])
		},
	}
}

func editorCommand() string {
	for _, name := range []string{"EDITOR", "VISUAL"} {
		if editor := strings.TrimSpace(os.Getenv(name)); editor != "" {
			return editor
		}
	}
	return "vi"
}

func editWorkspace(cmd *cobra.Command, name string) error {
	file, err := workspace.ExistingFile(name)
	if err != nil {
		return err
	}
	editor := editorCommand()
	run := exec.Command("/bin/sh", "-c", "exec "+editor+` "$@"`, editor, file)
	run.Stdin, run.Stdout, run.Stderr = cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	err = run.Run()
	signal.Stop(interrupts)
	if err != nil {
		return fmt.Errorf("bubble: error: the editor %q failed: %w; set EDITOR to the one you want, or open %q yourself", editor, err, file)
	}
	if _, err := workspace.Load(name); err != nil {
		return fmt.Errorf("%w. Your changes are saved; run `bubble workspaces edit %s` again to fix them", err, name)
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "bubble: workspace %s is valid; changes apply at the next start with `bubble shell --ws %s`\n", name, name)
	return nil
}
