package cli

import (
	"fmt"
	"io"
	"log/slog"
	"slices"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/logging"
	"bubble/internal/naming"
	"bubble/internal/vm"
	"bubble/internal/workspace"
)

var removeRepo = vm.RemoveRepo
var sandboxVMExists = vm.InstanceExists

var repoRmForce bool

type projectSandbox struct {
	vmName string
	cfg    config.Config
	cwd    string
}

func lookupProjectSandbox(cmd *cobra.Command) (projectSandbox, error) {
	cwd, err := projectFolder(cmd)
	if err != nil {
		return projectSandbox{}, err
	}
	name, err := naming.NameWithPostfix(cwd)
	if err != nil {
		return projectSandbox{}, err
	}
	cfg, err := newConfig(name)
	if err != nil {
		return projectSandbox{}, err
	}
	binding, hasBinding, err := config.ReadBinding(cfg)
	if err != nil {
		return projectSandbox{}, err
	}
	vmName := name
	if hasBinding && binding.Mode == config.BindingModeShared {
		vmName = vm.SharedVMName
	}
	return projectSandbox{vmName: vmName, cfg: cfg, cwd: cwd}, nil
}

var repoCmd = &cobra.Command{
	Use:   "repo",
	Short: "List or remove the other repos in this project's sandbox workspace",
	Long: `List or remove the repos added to this project's sandbox workspace with
"bubble shell --with <path>" or "bubble run --with <path>".

Each repo is copied into the sandbox at ~/bubble/<name>, read-only unless it was
added with --with <path>:rw. The list is kept on the host, so nothing in the
sandbox can change which repos are copied in or how they are mounted.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return cmd.Help()
	},
}

var repoLsCmd = &cobra.Command{
	Use:   "ls",
	Short: "List the repos in this project's sandbox workspace",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		target, err := lookupProjectSandbox(cmd)
		if err != nil {
			return err
		}
		repos, has, err := config.ReadRepos(target.cfg)
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		if !has {
			fmt.Fprintln(cmd.ErrOrStderr(), "bubble: this project has no sandbox workspace yet; run `bubble shell"+workspaceArg(cmd)+"` to create one")
			return nil
		}
		fmt.Fprintf(out, "~/bubble/%s\tmain, writable\t%s\n", repos.Main, sanitizeInline(target.cwd))
		for _, repo := range repos.Added {
			fmt.Fprintf(out, "~/bubble/%s\t%s\t%s\n", repo.Name, repo.Mode(), sanitizeInline(repo.Path))
		}
		return nil
	},
}

var repoRmCmd = &cobra.Command{
	Use:   "rm <name>",
	Short: "Remove a repo from this project's sandbox workspace",
	Long: `Remove an added repo from this project's sandbox workspace and delete its copy
in the sandbox. The host folder is never touched. Refused while a bubble session or
run for this directory is live.

A writable repo whose copy has changes that are not on the host is kept, unless
--force is given: apply them on the host first with
"bubble export --repo <name> --apply".`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		target, err := lookupProjectSandbox(cmd)
		if err != nil {
			return err
		}
		if err := logging.AttachFile(target.cfg.LogFilePath()); err != nil {
			slog.Warn("could not open log file", "path", target.cfg.LogFilePath(), "err", err)
		}
		repos, _, err := config.ReadRepos(target.cfg)
		if err != nil {
			return err
		}
		target.cfg.MainRepo = repos.Main
		target.cfg.AddedRepos = repos.Added

		exists, err := sandboxVMExists(target.vmName)
		if err != nil {
			return err
		}
		if exists {
			if err := checkPreflight(); err != nil {
				return err
			}
			if err := ensureExistingSandbox(target.vmName, target.cfg); err != nil {
				return err
			}
		}
		if err := removeRepo(target.vmName, target.cfg, args[0], exists, repoRmForce); err != nil {
			return err
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "bubble: removed repo %s from this workspace\n", args[0])
		if cmd.Flags().Changed("ws") {
			noteRepoStillListed(cmd.ErrOrStderr(), repos.Added, args[0])
		}
		return nil
	},
}

func noteRepoStillListed(out io.Writer, added []config.Repo, name string) {
	w, err := workspace.Load(workspaceFlag)
	if err != nil {
		return
	}
	for _, repo := range added {
		if repo.Name != name {
			continue
		}
		if slices.ContainsFunc(w.Repos, func(r workspace.Repo) bool { return samePath(r.Path, repo.Path) }) {
			fmt.Fprintf(out, "bubble: note: workspace %s still lists this repo, so the next start with --ws %s copies it in again; to stop that, take it out of %q\n", w.Name, w.Name, w.File)
		}
	}
}

func init() {
	addWorkspaceFlag(repoLsCmd)
	addWorkspaceFlag(repoRmCmd)
	repoRmCmd.Flags().BoolVarP(&repoRmForce, "force", "f", false, "remove a writable repo even if its copy has changes that are not on the host")
	repoCmd.AddCommand(repoLsCmd)
	repoCmd.AddCommand(repoRmCmd)
}
