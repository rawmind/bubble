package cli

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/naming"
	"bubble/internal/preset"
	"bubble/internal/vm"
	"bubble/internal/workspace"
)

type workspaceOptions struct {
	main          string
	presets       []string
	withs         []string
	as            string
	dockerfile    string
	setDockerfile bool
	setPresets    bool
	shared        bool
	allow         []string
}

func newWorkspacesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "workspaces",
		Aliases: []string{"workspace", "ws"},
		Short:   "Save, edit or list named workspaces",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(newWorkspacesCreateCmd(), newWorkspacesEditCmd(), &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the named workspaces that --ws can start",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return listWorkspaces(cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	})
	return cmd
}

func newWorkspacesCreateCmd() *cobra.Command {
	var opts workspaceOptions
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Save a setup as a named workspace",
		Long: `Write ~/.config/bubble/workspaces/<name>.yaml, so that "bubble shell --ws <name>" starts
the same setup from any folder. It takes the options of "bubble shell".

If the main folder already has a sandbox, the file also gets its added repos, its
folder name and its shared VM, and the presets and Dockerfile of its last finished image
build. --preset and -f replace those of the last build; --preset "" and -f "" leave them out.

Preset names are looked up in ~/.config/bubble/presets/ and the built-ins, never in the
current folder.

It starts nothing and never replaces a file.`,
		Example: `  bubble workspaces create acme
  bubble workspaces create acme --preset claude-code --with ../lib --with ../client:rw
  bubble workspaces create acme --main ~/work/app --preset claude-code --allow api.anthropic.com`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.setDockerfile = cmd.Flags().Changed("file")
			opts.setPresets = cmd.Flags().Changed("preset")
			if len(opts.presets) == 1 && strings.TrimSpace(opts.presets[0]) == "" {
				opts.presets = nil
			}
			return createWorkspace(cmd.OutOrStdout(), cmd.ErrOrStderr(), args[0], opts)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.main, "main", "", "the main project (default: the current folder)")
	flags.StringArrayVar(&opts.presets, "preset", nil, "a tool preset, by name (~/.config/bubble/presets/, then built-ins) or by path (repeatable; order is install order)")
	flags.StringArrayVar(&opts.withs, "with", nil, "another repo: <path>[=<name>][:rw|:ro] (repeatable). Read-only unless :rw is given")
	flags.StringVar(&opts.as, "as", "", "name of the main project's folder under ~/bubble in the sandbox (default: the host folder's name)")
	flags.StringVarP(&opts.dockerfile, "file", "f", "", "build the sandbox image from this Dockerfile instead of the embedded default")
	flags.BoolVar(&opts.shared, "shared", false, "use the single global shared VM (bubble-shared) instead of a per-project VM")
	flags.StringArrayVar(&opts.allow, "allow", nil, "a site the sandbox can reach, such as github.com or *.npmjs.org (repeatable). Without it, the sandbox can reach every site")
	_ = cmd.MarkFlagDirname("main")
	_ = cmd.RegisterFlagCompletionFunc("preset", completePresetNames)
	return cmd
}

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

func createWorkspace(out, notes io.Writer, name string, opts workspaceOptions) error {
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("bubble: error: could not determine current directory: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("bubble: error: could not resolve home directory: %w", err)
	}
	w := workspace.Workspace{Name: name, Main: cwd}
	if opts.main != "" {
		w.Main = pathFrom(cwd, home, opts.main)
	}
	if err := workspace.CheckNew(name, w.Main); err != nil {
		return err
	}
	saved, err := readSandboxSetup(w.Main)
	if err != nil {
		return err
	}
	noteOtherSandbox(notes, w.Main)
	var taken []string

	if err := setWorkspaceRepos(&w, saved.repos, opts, cwd, home); err != nil {
		if w.Main != cwd && hasAdvice(err) {
			return fmt.Errorf("%w\nbubble: note: run the bubble commands above in %q", err, w.Main)
		}
		return err
	}
	if len(saved.repos.Added) > 0 {
		taken = append(taken, "its added repos")
	}
	if w.As != "" && opts.as == "" {
		taken = append(taken, "its folder name")
	}
	w.Shared = opts.shared || saved.shared
	if saved.shared {
		taken = append(taken, "the shared VM")
	}

	switch {
	case len(opts.presets) > 0:
		if w.Presets, err = presetsForWorkspace(opts.presets, cwd, home); err != nil {
			return err
		}
	case !opts.setPresets && len(saved.presets) > 0:
		if w.Presets, err = presetsOfLastBuild(saved.presets); err != nil {
			return err
		}
		taken = append(taken, "the presets of its last image build")
	}

	switch {
	case opts.dockerfile != "":
		w.Dockerfile = pathFrom(cwd, home, opts.dockerfile)
		if err := checkDockerfile("-f", w.Dockerfile); err != nil {
			return err
		}
	case !opts.setDockerfile && saved.dockerfile != "":
		w.Dockerfile = filepath.Clean(saved.dockerfile)
		if err := checkDockerfile("-f", w.Dockerfile); err != nil {
			return fmt.Errorf("%w. The last image build used it; give another one with -f, or leave it out with -f \"\"", err)
		}
		taken = append(taken, "the Dockerfile of its last image build")
	}

	for _, raw := range opts.allow {
		site, err := workspace.SiteName(raw)
		if err != nil {
			return fmt.Errorf("bubble: error: --allow %s: %w", raw, err)
		}
		if !slices.Contains(w.Allow, site) {
			w.Allow = append(w.Allow, site)
		}
	}

	file, content, err := workspace.Create(w)
	if err != nil {
		return err
	}
	if len(taken) > 0 {
		fmt.Fprintf(notes, "bubble: this project has a sandbox; taking over %s\n", strings.Join(taken, ", "))
	}
	fmt.Fprintf(notes, "bubble: created workspace %s in %s\n", name, sanitizeInline(file))
	if _, err := out.Write(content); err != nil {
		return err
	}
	warnPresetsInRepos(notes, w)
	if len(w.Presets) == 0 {
		fmt.Fprintln(notes, "bubble: note: this workspace has no presets, so no agent is installed; to add one, add presets: [claude-code] to the file")
	}
	if len(w.Allow) == 0 {
		fmt.Fprintln(notes, "bubble: note: the sandbox can reach every site; to limit it, add allow: to the file")
	}
	fmt.Fprintf(notes, "bubble: start it from any folder with `bubble shell --ws %s`\n", name)
	return nil
}

func noteOtherSandbox(notes io.Writer, mainFolder string) {
	target := resolvedHome(mainFolder)
	if target == mainFolder || hasSandboxState(mainFolder) || !hasSandboxState(target) {
		return
	}
	fmt.Fprintf(notes, "bubble: note: %q leads to %q, which has a sandbox under that path. This workspace gets a new one; to use the existing one, give --main %q\n", mainFolder, target, target)
}

func hasSandboxState(folder string) bool {
	sandbox, err := naming.NameWithPostfix(folder)
	if err != nil {
		return false
	}
	cfg, err := newConfig(sandbox)
	if err != nil {
		return false
	}
	_, err = os.Stat(cfg.SandboxDir)
	return err == nil
}

type sandboxSetup struct {
	repos      config.Repos
	shared     bool
	presets    []string
	dockerfile string
}

func readSandboxSetup(mainFolder string) (sandboxSetup, error) {
	sandbox, err := naming.NameWithPostfix(mainFolder)
	if err != nil {
		return sandboxSetup{}, err
	}
	cfg, err := newConfig(sandbox)
	if err != nil {
		return sandboxSetup{}, err
	}
	var saved sandboxSetup
	if saved.repos, _, err = config.ReadRepos(cfg); err != nil {
		return sandboxSetup{}, err
	}
	binding, bound, err := config.ReadBinding(cfg)
	if err != nil {
		return sandboxSetup{}, err
	}
	saved.shared = bound && binding.Mode == config.BindingModeShared
	if saved.presets, err = vm.ImageMarkerPresets(cfg); err != nil {
		return sandboxSetup{}, fmt.Errorf("bubble: error: could not read what the last image build used: %w", err)
	}
	if saved.dockerfile, err = vm.ImageMarkerDockerfile(cfg); err != nil {
		return sandboxSetup{}, fmt.Errorf("bubble: error: could not read what the last image build used: %w", err)
	}
	return saved, nil
}

func setWorkspaceRepos(w *workspace.Workspace, stored config.Repos, opts workspaceOptions, cwd, home string) error {
	repos, _, err := resolveReposRequested(w.Main, cwd, home, stored, opts.withs, opts.as)
	if err != nil {
		return err
	}
	if opts.as != "" || repos.Main != filepath.Base(resolvedHome(w.Main)) {
		w.As = repos.Main
	}
	for _, repo := range repos.Added {
		r := workspace.Repo{Path: repo.Path, Writable: repo.Writable}
		if repo.Name != filepath.Base(repo.Path) {
			r.Name = repo.Name
		}
		w.Repos = append(w.Repos, r)
	}
	return nil
}

func presetsForWorkspace(args []string, cwd, home string) ([]string, error) {
	refs := make([]string, len(args))
	for i, raw := range args {
		refs[i] = strings.TrimSpace(raw)
		if !preset.IsSearchForm(refs[i]) {
			refs[i] = pathFrom(cwd, home, refs[i])
		}
	}
	_, err := preset.ResolveOutsideProject(refs)
	if err == nil {
		return refs, nil
	}
	for _, ref := range refs {
		if !preset.IsSearchForm(ref) || ref == "" {
			continue
		}
		if _, outside := resolveQuietly(ref); outside == nil {
			continue
		}
		if inside, insideErr := resolvePresets(cwd, []string{ref}); insideErr == nil && len(inside) == 1 {
			return nil, fmt.Errorf("bubble: error: --preset %s: a workspace finds presets by name only in %q and among the built-ins, never in a project folder; move the file there, or give it by path (--preset ./%s)", ref, preset.UserPresetDir(), filepath.Base(inside[0].SourceRef()))
		}
	}
	return nil, err
}

func presetsOfLastBuild(refs []string) ([]string, error) {
	names := make([]string, len(refs))
	for i, ref := range refs {
		if !preset.IsSearchForm(ref) {
			ref = filepath.Clean(ref)
		}
		if _, err := resolveQuietly(ref); err != nil {
			return nil, fmt.Errorf("bubble: error: the last image build used preset %q, which cannot be used now; give the presets with --preset, or leave them out with --preset \"\": %w", ref, err)
		}
		names[i] = userPresetName(ref)
	}
	if _, err := preset.ResolveOutsideProject(names); err != nil {
		return nil, err
	}
	return names, nil
}

func resolveQuietly(ref string) ([]preset.Preset, error) {
	warnings := preset.WarningWriter
	preset.WarningWriter = io.Discard
	defer func() { preset.WarningWriter = warnings }()
	return preset.ResolveOutsideProject([]string{ref})
}

func userPresetName(ref string) string {
	if preset.IsSearchForm(ref) || !samePath(filepath.Dir(ref), preset.UserPresetDir()) {
		return ref
	}
	name := strings.TrimSuffix(filepath.Base(ref), filepath.Ext(ref))
	found, err := resolveQuietly(name)
	if err != nil || !samePath(found[0].SourceRef(), ref) {
		return ref
	}
	return name
}

func warnPresetsInRepos(notes io.Writer, w workspace.Workspace) {
	folders := []string{w.Main}
	for _, repo := range w.Repos {
		if repo.Writable {
			folders = append(folders, repo.Path)
		}
	}
	for _, ref := range w.Presets {
		if preset.IsSearchForm(ref) {
			continue
		}
		target := resolvedHome(ref)
		if slices.ContainsFunc(folders, func(folder string) bool { return pathWithin(ref, folder) || pathWithin(target, folder) }) {
			fmt.Fprintf(notes, "bubble: warning: preset %q is inside a project that the agent can change; a patch you apply can change the preset, and --ws then installs it without asking. To prevent that, move it to %q\n", ref, preset.UserPresetDir())
		}
	}
}

func pathFrom(cwd, home, p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		p = home + p[1:]
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p)
}

func listWorkspaces(out, notes io.Writer) error {
	names, err := workspace.Names()
	if err != nil {
		return err
	}
	if len(names) == 0 {
		fmt.Fprintln(notes, "bubble: you have no saved workspaces; save the setup of a project with `bubble workspaces create <name>` in its folder")
		return nil
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tMAIN\tSTATUS")
	var problems []string
	for _, name := range names {
		status := "ok"
		if _, err := workspace.Load(name); err != nil {
			status = "invalid"
			problems = append(problems, fmt.Sprintf("  %s: %s", name, presetText(strings.TrimPrefix(err.Error(), "bubble: error: "))))
		}
		folder, err := workspace.MainFolder(name)
		if err != nil || folder == "" {
			folder = "-"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\n", name, presetText(folder), status)
	}
	if err := table.Flush(); err != nil {
		return err
	}
	if len(problems) > 0 {
		fmt.Fprintf(out, "\nProblems:\n%s\n", strings.Join(problems, "\n"))
	}
	return nil
}

func init() {
	rootCmd.AddCommand(newWorkspacesCmd())
}
