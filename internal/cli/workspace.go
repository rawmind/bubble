package cli

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/preset"
	"bubble/internal/workspace"
)

const workspaceFlagUsage = "use the named workspace from ~/.config/bubble/workspaces/<name>.yaml, from any folder: its main repo, added repos and presets"

var workspaceFlag string

type sandboxRequest struct {
	projectDir string
	callerDir  string
	shared     bool
	as         string
	withs      []string
	workspace  *workspace.Workspace
}

func newSandboxRequest(cwd string, useWorkspace bool) (sandboxRequest, error) {
	req := sandboxRequest{projectDir: cwd, callerDir: cwd, shared: sharedFlag, as: asFlag, withs: withFlag}
	if !useWorkspace {
		return req, nil
	}
	w, err := workspace.Load(workspaceFlag)
	if err != nil {
		return sandboxRequest{}, err
	}
	req.workspace = &w
	req.projectDir = w.Main
	req.shared = req.shared || w.Shared
	if req.as == "" {
		req.as = w.As
	}
	if err := checkNotInWorkspace(w, cwd, withFlag); err != nil {
		return sandboxRequest{}, err
	}
	req.withs = append(w.WithArgs(), withFlag...)
	return req, nil
}

func checkNotInWorkspace(w workspace.Workspace, callerDir string, withs []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("bubble: error: could not resolve home directory: %w", err)
	}
	for _, raw := range withs {
		spec, err := parseWithFlag(raw)
		if err != nil {
			return err
		}
		path, err := resolveRepoPath(spec.path, callerDir, home)
		if err != nil {
			return fmt.Errorf("bubble: error: --with %s: %w", raw, err)
		}
		if slices.ContainsFunc(w.Repos, func(r workspace.Repo) bool { return samePath(r.Path, path) }) {
			return fmt.Errorf("bubble: error: --with %s: this repo is already in workspace %s; leave out --with, and to change its name or mode edit name: or writable: in %q", raw, w.Name, w.File)
		}
	}
	return nil
}

func (r sandboxRequest) explain(err error) error {
	if err == nil || r.workspace == nil {
		return err
	}
	where := ""
	if strings.Contains(err.Error(), "`bubble repo ") {
		where = fmt.Sprintf("; run `bubble repo` commands in %q", r.projectDir)
	}
	return fmt.Errorf("%w (while starting workspace %s from %q%s)", err, r.workspace.Name, r.workspace.File, where)
}

func (r sandboxRequest) presets() ([]preset.Preset, error) {
	if r.workspace == nil {
		return resolvePresets(r.callerDir, presetFlag)
	}
	fromFile, err := preset.ResolveOutsideProject(r.workspace.Presets)
	if err != nil {
		return nil, err
	}
	fromFlags, err := resolvePresets(r.callerDir, presetFlag)
	if err != nil {
		return nil, err
	}
	return preset.Combine(fromFile, fromFlags)
}

func (r sandboxRequest) noteUnlistedRepos(cfg config.Config) {
	if r.workspace == nil {
		return
	}
	for _, repo := range cfg.AddedRepos {
		requested := slices.ContainsFunc(cfg.RepoAdds, func(add config.RepoAdd) bool { return add.Name == repo.Name })
		if !requested {
			fmt.Fprintf(os.Stderr, "bubble: note: repo %s is still in the sandbox but not in workspace %s; to remove it, run `bubble repo rm %s` in %s\n", repo.Name, r.workspace.Name, repo.Name, sanitizeInline(r.projectDir))
		}
	}
}

func hintWorkspace() {
	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	names, err := workspace.FindByMain(cwd)
	if err != nil || len(names) == 0 {
		return
	}
	w, err := workspace.Load(names[0])
	if err != nil {
		return
	}
	here, err := naming.NameWithPostfix(cwd)
	if err != nil {
		return
	}
	there, err := naming.NameWithPostfix(w.Main)
	if err != nil {
		return
	}
	if here != there {
		fmt.Fprintf(os.Stderr, "bubble: note: this folder is the main repo of workspace %s, but the workspace file spells it %q, so `bubble shell --ws %s` uses a different sandbox than this one; to use one sandbox, set main: to %q\n", w.Name, w.Main, w.Name, cwd)
		return
	}
	fmt.Fprintf(os.Stderr, "bubble: note: this folder is the main repo of workspace %s; use `bubble shell --ws %s` to start with its repos and presets\n", names[0], names[0])
}

func completeWorkspaceNames(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	names, err := workspace.Names()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return slices.DeleteFunc(names, func(n string) bool { return !strings.HasPrefix(n, toComplete) }), cobra.ShellCompDirectiveNoFileComp
}
