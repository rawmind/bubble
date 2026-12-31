package cli

import (
	"errors"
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
check the file when the editor closes. Changes apply at the next start with --ws. A new
main: applies to every command with --ws right away.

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

func runEditor(cmd *cobra.Command, editor, file string) error {
	run := exec.Command("/bin/sh", "-c", "trap : INT\n"+editor+` "$@"`, editor, file)
	run.Stdin, run.Stdout, run.Stderr = cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	return run.Run()
}

func editorDidNotStart(err error) bool {
	var exit *exec.ExitError
	return err != nil && (!errors.As(err, &exit) || exit.ExitCode() == 126 || exit.ExitCode() == 127)
}

func editWorkspace(cmd *cobra.Command, name string) error {
	file, err := workspace.ExistingFile(name)
	if err != nil {
		return err
	}
	editor := editorCommand()
	editorErr := runEditor(cmd, editor, file)
	if editorDidNotStart(editorErr) {
		return fmt.Errorf("bubble: error: could not start the editor %q: %w; set EDITOR to the one you want, or open %q yourself", editor, editorErr, file)
	}
	if editorErr != nil {
		editorErr = fmt.Errorf("the editor %q ended with an error: %w", editor, editorErr)
	}

	if _, err := workspace.ExistingFile(name); err != nil {
		return err
	}
	w, err := checkWorkspace(name)
	if err != nil {
		if editorErr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "bubble: warning: %v\n", editorErr)
		}
		return fmt.Errorf("%w. The file is kept; run `bubble workspaces edit %s` to change it", err, name)
	}
	if editorErr != nil {
		return fmt.Errorf("bubble: error: %w; the workspace file is valid", editorErr)
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "bubble: workspace %s is valid; start it with `bubble shell --ws %s`\n", name, name)
	if saved, err := readSandboxSetup(w.Main); err == nil && saved.shared && !w.Shared {
		fmt.Fprintln(cmd.ErrOrStderr(), "bubble: note: this project uses the shared VM; add shared: true to the file, or give --shared at every start")
	}
	return nil
}
