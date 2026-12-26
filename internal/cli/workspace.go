package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"bubble/internal/config"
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

func newSandboxRequest(cwd string) (sandboxRequest, error) {
	req := sandboxRequest{projectDir: cwd, callerDir: cwd, shared: sharedFlag, as: asFlag, withs: withFlag}
	if workspaceFlag == "" {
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
	req.withs = w.WithArgs()
	for _, raw := range withFlag {
		req.withs = append(req.withs, withFromDir(cwd, raw))
	}
	return req, nil
}

func withFromDir(dir, raw string) string {
	spec, err := parseWithFlag(raw)
	if err != nil || filepath.IsAbs(spec.path) || spec.path == "~" || strings.HasPrefix(spec.path, "~/") {
		return raw
	}
	return dir + "/" + raw
}

func (r sandboxRequest) explain(err error) error {
	if err == nil || r.workspace == nil {
		return err
	}
	return fmt.Errorf("%w (while starting workspace %s from %q)", err, r.workspace.Name, r.workspace.File)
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
	if workspaceFlag != "" {
		return
	}
	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	names, err := workspace.FindByMain(cwd)
	if err != nil || len(names) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "bubble: note: this folder is the main repo of workspace %s; use `bubble shell -w %s` to start with its repos and presets\n", names[0], names[0])
}

func completeWorkspaceNames(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	names, err := workspace.Names()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return slices.DeleteFunc(names, func(n string) bool { return !strings.HasPrefix(n, toComplete) }), cobra.ShellCompDirectiveNoFileComp
}
