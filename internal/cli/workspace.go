package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/preset"
	"bubble/internal/vm"
	"bubble/internal/workspace"
)

const workspaceFlagUsage = "use the named workspace from ~/.config/bubble/workspaces/<name>.yaml, from any folder"

var workspaceFlag string

func addWorkspaceFlag(cmd *cobra.Command) {
	cmd.Flags().StringVar(&workspaceFlag, "ws", "", workspaceFlagUsage)
	_ = cmd.RegisterFlagCompletionFunc("ws", completeWorkspaceNames)
	run := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		err := run(cmd, args)
		if !cmd.Flags().Changed("ws") || !hasAdvice(err) {
			return err
		}
		return fmt.Errorf("%w\n%s", err, workspaceAdvice(cmd))
	}
}

const adviceMark = "`bubble "

func hasAdvice(err error) bool {
	return err != nil && strings.Contains(err.Error(), adviceMark)
}

func workspaceAdvice(cmd *cobra.Command) string {
	return fmt.Sprintf("bubble: note: this is about workspace %s, so add%s to the bubble commands above", workspaceFlag, workspaceArg(cmd))
}

type adviceWatcher struct {
	out  io.Writer
	seen *bool
}

func (w adviceWatcher) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(adviceMark)) {
		*w.seen = true
	}
	return w.out.Write(p)
}

func workspaceArg(cmd *cobra.Command) string {
	if !cmd.Flags().Changed("ws") {
		return ""
	}
	return " --ws " + workspaceFlag
}

func projectFolder(cmd *cobra.Command) (string, error) {
	if cmd.Flags().Changed("ws") {
		w, err := workspace.Load(workspaceFlag)
		return w.Main, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("bubble: error: could not determine current directory: %w", err)
	}
	return cwd, nil
}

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

func (r sandboxRequest) dockerfile() (string, error) {
	if dockerfileFlag != "" {
		path := dockerfileFlag
		if !filepath.IsAbs(path) {
			path = filepath.Join(r.callerDir, path)
		}
		return path, checkDockerfile("-f", path)
	}
	if r.workspace == nil || r.workspace.Dockerfile == "" {
		return "", nil
	}
	path := r.workspace.Dockerfile
	return path, r.explain(checkDockerfile("dockerfile:", path))
}

func checkDockerfile(setting, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("bubble: error: cannot read Dockerfile %q: %w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("bubble: error: %s path %q is a directory, not a Dockerfile", setting, path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("bubble: error: %s path %q is not a regular file", setting, path)
	}
	probe, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("bubble: error: cannot read Dockerfile %q: %w", path, err)
	}
	probe.Close()
	if bad := preset.MarkerLineBreaker(path); bad != "" {
		return fmt.Errorf("bubble: error: %s path %q contains %s; it would forge a line boundary in the image-built marker", setting, path, bad)
	}
	return nil
}

func (r sandboxRequest) limitSites(cfg *config.Config) error {
	if r.workspace == nil || !r.workspace.LimitSites {
		return nil
	}
	if networkFlag != "" {
		return errors.New("bubble: error: --network does not work together with allow:, which gives the sandbox a network of its own; leave out --network")
	}
	cfg.LimitSites = true
	cfg.AllowedSites = r.workspace.Allow
	return nil
}

func (r sandboxRequest) announce() {
	if r.workspace == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "bubble: workspace %s (main: %s)\n", r.workspace.Name, sanitizeInline(r.projectDir))
	if !r.workspace.LimitSites {
		return
	}
	sites := strings.Join(r.workspace.Allow, ", ")
	if sites == "" {
		sites = "none"
	}
	fmt.Fprintf(os.Stderr, "bubble: sites the sandbox can reach: %s\n", sites)
}

func workspacesOnVM(vmName string, bySandbox map[string]string) string {
	if vmName != vm.SharedVMName {
		if boundToSharedVM(vmName) {
			return ""
		}
		return bySandbox[vmName]
	}
	var names []string
	for sandbox, name := range bySandbox {
		if boundToSharedVM(sandbox) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

func boundToSharedVM(sandbox string) bool {
	cfg, err := newConfig(sandbox)
	if err != nil {
		return false
	}
	binding, bound, err := config.ReadBinding(cfg)
	return err == nil && bound && binding.Mode == config.BindingModeShared
}

func (r sandboxRequest) noteUnlistedRepos(cfg config.Config) {
	if r.workspace == nil {
		return
	}
	for _, repo := range cfg.AddedRepos {
		requested := slices.ContainsFunc(cfg.RepoAdds, func(add config.RepoAdd) bool { return add.Name == repo.Name })
		if !requested {
			fmt.Fprintf(os.Stderr, "bubble: note: repo %s is still in the sandbox but not in workspace %s; to remove it, run `bubble repo rm %s --ws %s`\n", repo.Name, r.workspace.Name, repo.Name, r.workspace.Name)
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
	fmt.Fprintf(os.Stderr, "bubble: note: this folder is the main repo of workspace %s; use `bubble shell --ws %s` to start with its repos, presets and Dockerfile\n", names[0], names[0])
}

func completeWorkspaceNames(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	names, err := workspace.Names()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return slices.DeleteFunc(names, func(n string) bool { return !strings.HasPrefix(n, toComplete) }), cobra.ShellCompDirectiveNoFileComp
}
