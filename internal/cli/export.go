package cli

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/export"
	"bubble/internal/logging"
	"bubble/internal/naming"
	"bubble/internal/vm"
	"bubble/internal/workspace"
)

var exportChanges = vm.ExportChanges

var exportApply bool
var exportDryRun bool
var exportMerge bool
var exportNoUntracked bool
var exportOutput string
var exportStdout bool
var exportRepo string
var exportAllowDelete bool
var exportPending string

var exportCmd = &cobra.Command{
	Use:   "export",
	Short: "Export the agent's changes as a patch file you can apply on the host",
	Long: `Capture the agent's sandboxed changes as a patch file you can review and
apply on the host.

The host builds the patch itself. When bubble copies a repo into the sandbox,
it keeps a snapshot of what it copied. bubble export lists the sandbox copy,
reads the files the agent changed or added, and diffs them against that
snapshot with host git. The agent's .git, index and commits are never read.
An export can only change files that were copied into the sandbox, and add
files where the host has none. By default the patch is written to:

    ~/.config/bubble/output/<slug>/changes.patch

New files are included unless git ignores them (the sandbox's .gitignore
files, plus the host's own excludes as they were at copy time). Any previous
export at the default path is overwritten.

Flags:

    --apply           apply the patch to the host working tree in one step
                      (never auto-commits, keeps the index clean); the patch
                      is also saved at the default path; cannot be combined
                      with -o/--output or --stdout
    --allow-delete    with --apply, also delete files that git cannot bring
                      back on the host (untracked files, or files with
                      uncommitted changes); without it, --apply stops first
    --merge           not available in this version yet
    --dry-run         preview a diffstat plus the new-file list, writing
                      and applying nothing; cannot be combined with --apply
    -o, --output PATH write the patch to PATH instead of the default path
    --stdout          stream the patch to stdout (sugar for -o -); human-facing
                      output goes to stderr so stdout stays a clean patch
    --no-untracked    leave out every file that was not copied in
    --pending applied|dropped
                      settle an --apply that did not finish: "applied" if you
                      finished it by hand, "dropped" if you undid it. After
                      you apply a patch yourself, "applied" records what the
                      host now holds, so the next export starts from it

When the workspace has writable added repos (--with <path>:rw), each writable
repo, the main one included, is exported on its own, against its own
snapshot, and written as <name>.patch in the output folder ("/" in a name
becomes "+"). Every repo is checked before any patch is written or applied.
-o and --stdout then need --repo <name>, which exports only that repo and
leaves the other repos' patches as they were. Read-only repos are never
exported. A full export removes the patches bubble wrote earlier for these
repos, so the folder only holds this export's patches.

After --apply, the next export starts from the applied state. This command
requires an existing sandbox that bubble copied the project into; if none
exists yet, run "bubble shell" first.`,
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

		if repos, hasRepos, err := config.ReadRepos(cfg); err != nil {
			return err
		} else if hasRepos {
			cfg.MainRepo = repos.Main
			cfg.AddedRepos = repos.Added
		} else if exportRepo != "" {
			return fmt.Errorf("bubble: error: --repo %s: this project has no repo list yet; run `bubble shell` first", exportRepo)
		}

		if exportApply {
			if err := checkApplyOutsideSettings(cfg.AddedRepos, exportRepo); err != nil {
				return err
			}
		}

		vmName := name
		if hasBinding && binding.Mode == config.BindingModeShared {
			vmName = vm.SharedVMName
		}

		opts := export.Options{
			Apply:       exportApply,
			DryRun:      exportDryRun,
			Merge:       exportMerge,
			NoUntracked: exportNoUntracked,
			AllowDelete: exportAllowDelete,
			Pending:     exportPending,
			Output:      output,
			Repo:        exportRepo,
		}
		if !cmd.Flags().Changed("ws") {
			return exportChanges(vmName, cfg, cwd, opts)
		}

		var advised bool
		opts.InfoWriter = adviceWatcher{out: os.Stdout, seen: &advised}
		opts.NoteWriter = adviceWatcher{out: os.Stderr, seen: &advised}
		err = exportChanges(vmName, cfg, cwd, opts)
		if advised && !hasAdvice(err) {
			fmt.Fprintln(os.Stderr, workspaceAdvice(cmd))
		}
		return err
	},
}

func checkApplyOutsideSettings(added []config.Repo, only string) error {
	for _, repo := range added {
		if !repo.Writable || (only != "" && repo.Name != only) {
			continue
		}
		if err := workspace.CheckOutsideSettings(repo.Path); err != nil {
			return fmt.Errorf("bubble: error: nothing was applied, because repo %s may not change bubble's settings: %w. To keep its changes, write the patch with `bubble export --repo %s` and review it; then remove the repo with `bubble repo rm --force %s`", repo.Name, err, repo.Name, repo.Name)
		}
	}
	return nil
}

func init() {
	addWorkspaceFlag(exportCmd)
	exportCmd.Flags().BoolVar(&exportApply, "apply", false, "apply the patch to the host working tree (terminal; keeps the index clean, never auto-commits)")
	exportCmd.Flags().BoolVar(&exportMerge, "merge", false, "not available in this version yet")
	exportCmd.Flags().BoolVar(&exportAllowDelete, "allow-delete", false, "with --apply, also delete files that git cannot bring back on the host")
	exportCmd.Flags().StringVar(&exportPending, "pending", "", "settle an --apply that did not finish, or record a patch you applied by hand: applied or dropped")
	exportCmd.Flags().BoolVar(&exportDryRun, "dry-run", false, "preview a diffstat plus the new-file list without writing or applying anything")
	exportCmd.Flags().StringVarP(&exportOutput, "output", "o", "", "write the patch to this path instead of the default (use - to stream to stdout)")
	exportCmd.Flags().BoolVar(&exportStdout, "stdout", false, "stream the patch to stdout (sugar for -o -); human-facing output goes to stderr")
	exportCmd.Flags().StringVar(&exportRepo, "repo", "", "export only this writable repo of the workspace (needed with -o/--output or --stdout when there is more than one)")
	exportCmd.Flags().BoolVar(&exportNoUntracked, "no-untracked", false, "leave out every file that was not copied in")
}
