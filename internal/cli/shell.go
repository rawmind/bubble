package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/preflight"
	"bubble/internal/vm"
)

var checkPreflight = preflight.Check
var newConfig = config.New
var ensureVM = vm.Ensure
var enterVMShell = vm.EnterShell

// shellCmd implements `bubble shell` (D-01). Registration happens once, in
// root.go's init(), to keep a single registration site.
var shellCmd = &cobra.Command{
	Use:   "shell",
	Short: "Create or resume the project sandbox and drop into a container shell",
	Long: `Create or resume the Lima VM + gVisor container sandbox for the current
project directory and drop into an interactive shell inside it.

The sandbox is named deterministically from the current directory's
absolute path, so re-running "bubble shell" from the same project resumes
the same sandbox.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		// The preflight gate runs first — no VM work (or even
		// naming/config computation) is attempted until limactl is
		// confirmed present and at a supported version (ERR-01, ERR-02).
		if err := checkPreflight(); err != nil {
			return err
		}

		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("bubble: error: could not determine current directory: %w", err)
		}

		name, err := naming.Name(cwd)
		if err != nil {
			return err
		}

		cfg, err := newConfig(name)
		if err != nil {
			return err
		}

		if err := ensureVM(name, cfg, cwd); err != nil {
			return err
		}

		if err := enterVMShell(name, cwd); err != nil {
			return err
		}
		return nil
	},
}
