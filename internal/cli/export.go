package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"bubble/internal/naming"
	"bubble/internal/vm"
)

// exportChanges is a new, export-specific overridable package-level var —
// distinct from shell.go's ensureVM/enterVMShell, per 04-RESEARCH.md's
// explicit guidance to keep export's vars distinct from shell's.
var exportChanges = vm.ExportChanges

// exportCmd implements `bubble export`. Registration happens once, in
// root.go's init(), to keep a single registration site.
var exportCmd = &cobra.Command{
	Use:   "export",
	Short: "Export the agent's changes as a patch file you can apply on the host",
	Long: `Capture the agent's sandboxed changes as a patch file you can review and
apply on the host.

Runs "git diff --binary HEAD" from inside the sandbox container, relative
to HEAD, and writes the result to a fixed path:

    ~/.config/bubble/output/<slug>/changes.patch

Any previous export at that path is overwritten. Untracked files (never
staged with "git add") are listed as a warning and are always excluded
from the patch.

This command requires an existing sandbox — if none exists yet, run
"bubble shell" first. It also requires the host's "git rev-parse HEAD" to
match the sandbox's; if they differ, re-run "bubble shell" to resync the
workspace before exporting again.`,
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

		return exportChanges(name, cfg, cwd)
	},
}
