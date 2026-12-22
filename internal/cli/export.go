package cli

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/logging"
	"bubble/internal/naming"
	"bubble/internal/vm"
)

var exportChanges = vm.ExportChanges

var exportApply bool
var exportDryRun bool
var exportMerge bool
var exportNoUntracked bool
var exportOutput string
var exportStdout bool
var exportRepo string

var exportCmd = &cobra.Command{
	Use:   "export",
	Short: "Export the agent's changes as a patch file you can apply on the host",
	Long: `Capture the agent's sandboxed changes as a patch file you can review and
apply on the host.

Runs "git diff --binary" from inside the sandbox container, relative to the
host's HEAD, and by default writes the result to a fixed path:

    ~/.config/bubble/output/<slug>/changes.patch

Untracked files (never staged with "git add") are captured by default as
new-file additions in the same patch; pass --no-untracked to restore the old
tracked-only export. Any previous export at the default path is overwritten.

Flags:

    --apply           apply the patch to the host working tree in one step
                      (never auto-commits, keeps the index clean); terminal —
                      cannot be combined with -o/--output or --stdout
    --merge           opt into "git apply --3way" merge-where-possible with
                      conflict markers; only valid together with --apply
    --dry-run         preview a diffstat plus the untracked-file list, writing
                      and applying nothing; cannot be combined with --apply
    -o, --output PATH write the patch to PATH instead of the default path
    --stdout          stream the patch to stdout (sugar for -o -); human-facing
                      output goes to stderr so stdout stays a clean patch
    --no-untracked    exclude untracked files, restoring tracked-only export

When the workspace has writable added repos (--with <path>:rw), each writable
repo, the main one included, is exported on its own, relative to its own host
commit, and written as <name>.patch in the output folder ("/" in a name becomes
"+"). If any repo's host commit no longer fits, nothing is written. --apply
checks every patch before it changes any host repo; with --merge it does not,
and applies each patch in turn. -o and --stdout then need --repo <name>, which
exports only that repo and leaves the other repos' patches as they were.
Read-only repos are never exported. A full export removes the patches bubble
wrote earlier for these repos, so the folder only holds this export's patches.

This command requires an existing sandbox — if none exists yet, run
"bubble shell" first. It also requires the host's "git rev-parse HEAD" to
match the sandbox's; if they differ, check out the matching commit on the
host, or run "bubble reset" to re-import the host project into the workspace
before exporting again (reset discards unexported sandbox changes).`,
	RunE: func(cmd *cobra.Command, args []string) error {

		if exportDryRun && exportApply {
			return fmt.Errorf("bubble: error: --dry-run and --apply cannot be combined; --dry-run only previews and never applies")
		}

		if exportApply && cmd.Flags().Changed("output") {
			return fmt.Errorf("bubble: error: --apply is terminal and cannot be combined with -o/--output; drop one")
		}

		if exportApply && exportStdout {
			return fmt.Errorf("bubble: error: --apply is terminal and cannot be combined with --stdout; drop one")
		}

		if exportMerge && !exportApply {
			return fmt.Errorf("bubble: error: --merge is only valid together with --apply")
		}

		if cmd.Flags().Changed("output") && exportStdout {
			return fmt.Errorf("bubble: error: -o/--output and --stdout cannot be combined; use --stdout (or -o -) alone to stream")
		}

		output := exportOutput
		if exportStdout {
			output = "-"
		}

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

		binding, hasBinding, err := config.ReadBinding(cfg)
		if err != nil {
			return err
		}

		if repos, hasRepos, err := config.ReadRepos(cfg); err != nil {
			return err
		} else if hasRepos {
			cfg.MainRepo = repos.Main
			cfg.AddedRepos = repos.Added
		} else if exportRepo != "" {
			return fmt.Errorf("bubble: error: --repo %s: this project has no repo list yet; run `bubble shell` first", exportRepo)
		}

		vmName := name
		if hasBinding && binding.Mode == config.BindingModeShared {
			vmName = vm.SharedVMName
		}

		return exportChanges(vmName, cfg, cwd, vm.ExportOptions{
			Apply:       exportApply,
			DryRun:      exportDryRun,
			Merge:       exportMerge,
			NoUntracked: exportNoUntracked,
			Output:      output,
			Repo:        exportRepo,
		})
	},
}

func init() {
	exportCmd.Flags().BoolVar(&exportApply, "apply", false, "apply the patch to the host working tree (terminal; keeps the index clean, never auto-commits)")
	exportCmd.Flags().BoolVar(&exportMerge, "merge", false, "opt into git apply --3way merge-where-possible with conflict markers (only valid with --apply)")
	exportCmd.Flags().BoolVar(&exportDryRun, "dry-run", false, "preview a diffstat plus the untracked-file list without writing or applying anything")
	exportCmd.Flags().StringVarP(&exportOutput, "output", "o", "", "write the patch to this path instead of the default (use - to stream to stdout)")
	exportCmd.Flags().BoolVar(&exportStdout, "stdout", false, "stream the patch to stdout (sugar for -o -); human-facing output goes to stderr")
	exportCmd.Flags().StringVar(&exportRepo, "repo", "", "export only this writable repo of the workspace (needed with -o/--output or --stdout when there is more than one)")
	exportCmd.Flags().BoolVar(&exportNoUntracked, "no-untracked", false, "exclude untracked files, restoring tracked-only export")
}
