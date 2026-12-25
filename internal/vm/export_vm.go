package vm

import (
	"fmt"
	"os"
	"strings"

	"bubble/internal/config"
)

var ensureExistingVM = EnsureExisting

func exportTargets(cfg config.Config, projectDir, only string) ([]exportTarget, bool, error) {
	multi := len(cfg.WritableRepos()) > 1
	main := exportTarget{name: cfg.MainRepo, hostDir: projectDir, defaultPath: cfg.PatchFilePath(), recordDir: cfg.CopyRecordDir(config.CopyRecordKey("")), rules: currentRules(projectDir)}
	if multi {
		main.defaultPath = cfg.RepoPatchFilePath(cfg.MainRepo)
	}
	targets := []exportTarget{}
	if only == "" || only == cfg.MainRepo {
		targets = append(targets, main)
	}
	found := only == "" || only == cfg.MainRepo
	for _, repo := range cfg.AddedRepos {
		if only != "" && repo.Name != only {
			continue
		}
		found = true
		if !repo.Writable {
			if only != "" {
				return nil, multi, fmt.Errorf("bubble: error: repo %s is read-only, so it is never exported; the agent cannot change it", repo.Name)
			}
			continue
		}
		targets = append(targets, addedExportTarget(cfg, repo))
	}
	if !found {
		return nil, multi, fmt.Errorf("bubble: error: no repo named %q in this workspace — `bubble repo ls` lists them", only)
	}
	return targets, multi, nil
}

func copyPaths(vmName string, cfg config.Config, targets []exportTarget) ([]string, error) {
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(targets))
	for i, t := range targets {
		if t.added {
			paths[i], _ = addedRepoPaths(guestHome, vmName, cfg, t.name)
		} else {
			paths[i] = guestHome + "/" + workspaceRelPathFor(vmName, cfg)
		}
	}
	return paths, nil
}

func attachReaders(lock workspaceLock, vmName string, cfg config.Config, targets []exportTarget, copies []string) {
	for i := range targets {
		targets[i].read = copyReader(lock, vmName, cfg, copies[i])
	}
}

func addedExportTarget(cfg config.Config, repo config.Repo) exportTarget {
	return exportTarget{name: repo.Name, added: true, hostDir: repo.Path, defaultPath: cfg.RepoPatchFilePath(repo.Name), recordDir: cfg.CopyRecordDir(config.CopyRecordKey(repo.Name)), rules: currentRules(repo.Path)}
}

func currentRules(hostDir string) func() ([]string, error) {
	return func() ([]string, error) {
		m, err := readBubbleIgnore(hostDir)
		return m.rulesInOrder(), err
	}
}

func ExportChanges(vmName string, cfg config.Config, projectDir string, opts ExportOptions) error {
	if err := validateExportOptions(opts); err != nil {
		return err
	}

	infoW := opts.InfoWriter
	if infoW == nil {
		infoW = os.Stdout
	}
	if opts.Output == "-" {
		infoW = os.Stderr
	}

	targets, multi, err := exportTargets(cfg, projectDir, opts.Repo)
	if err != nil {
		return err
	}
	if opts.Pending != "" {
		return withWorkspaceLock(cfg, func(workspaceLock) error {
			return settlePending(targets, multi, opts.Pending, infoW)
		})
	}
	if len(targets) == 1 && opts.Output != "" && opts.Output != "-" && isDefaultPatchPath(targets[0].defaultPath, opts.Output) {
		opts.Output = ""
	}
	if len(targets) > 1 && opts.Output != "" {
		return fmt.Errorf("bubble: error: this workspace has %d writable repos (%s), so -o/--output and --stdout need --repo <name>; without them, bubble export writes one patch per repo to %s", len(targets), strings.Join(cfg.WritableRepos(), ", "), cfg.OutputDir())
	}

	if err := checkHostGitAvailable(); err != nil {
		return err
	}
	if err := ensureExistingVM(vmName, cfg); err != nil {
		return err
	}
	if err := ensureShellImage(vmName, cfg); err != nil {
		return err
	}
	copies, err := copyPaths(vmName, cfg, targets)
	if err != nil {
		return err
	}

	return withWorkspaceLock(cfg, func(lock workspaceLock) error {
		if err := refuseUnfinishedExportTargets(vmName, cfg, targets); err != nil {
			return err
		}
		attachReaders(lock, vmName, cfg, targets, copies)
		return runExport(cfg, targets, multi, opts, infoW)
	})
}

func refuseUnfinishedExportTargets(vmName string, cfg config.Config, targets []exportTarget) error {
	var added []config.Repo
	for _, t := range targets {
		if !t.added {
			if err := refuseUnfinishedWorkspace(vmName, cfg); err != nil {
				return err
			}
			continue
		}
		for _, repo := range cfg.AddedRepos {
			if repo.Name == t.name {
				added = append(added, repo)
			}
		}
	}
	if len(added) == 0 {
		return nil
	}
	only := cfg
	only.AddedRepos = added
	states, err := probeAddedRepos(vmName, only)
	if err != nil {
		return err
	}
	for _, repo := range added {
		if addedRepoNeedsCopy(repo, states[repo.Name]) {
			return fmt.Errorf("bubble: error: repo %s is not fully copied into the sandbox, so there is nothing reliable to export from it — run `bubble shell` to finish copying it, or `bubble export --repo <name>` for another repo, then re-run", repo.Name)
		}
	}
	return nil
}
