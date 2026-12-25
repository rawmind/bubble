package vm

import (
	"fmt"
	"os"
	"strings"

	"bubble/internal/config"
)

type exportWorkspace interface {
	Prepare() error
	Lock(run func() error) error
	CheckCopied(repos []string) error
	Reader(repo string) sandboxReader
}

func exportTargets(cfg config.Config, projectDir, only string) ([]exportTarget, bool, error) {
	multi := len(cfg.WritableRepos()) > 1
	main := exportTarget{name: cfg.MainRepo, hostDir: projectDir, defaultPath: cfg.PatchFilePath(), recordDir: cfg.CopyRecordDir(config.CopyRecordKey(""))}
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

func addedExportTarget(cfg config.Config, repo config.Repo) exportTarget {
	return exportTarget{name: repo.Name, added: true, hostDir: repo.Path, defaultPath: cfg.RepoPatchFilePath(repo.Name), recordDir: cfg.CopyRecordDir(config.CopyRecordKey(repo.Name))}
}

func (t exportTarget) addedName() string {
	if t.added {
		return t.name
	}
	return ""
}

func attachReaders(ws exportWorkspace, targets []exportTarget) {
	for i := range targets {
		targets[i].read = ws.Reader(targets[i].addedName())
	}
}

func unexportedChanges(ws exportWorkspace, cfg config.Config, repo config.Repo) (summary string, found bool, err error) {
	err = ws.Lock(func() error {
		targets := []exportTarget{addedExportTarget(cfg, repo)}
		attachReaders(ws, targets)
		r, err := buildExportRetrying(targets[0], false, true)
		if err != nil {
			return err
		}
		defer r.close()
		summary = r.summary()
		found = len(r.patch) > 0 && !r.alreadyOnHost()
		return nil
	})
	return summary, found, err
}

func exportChanges(ws exportWorkspace, cfg config.Config, projectDir string, opts ExportOptions) error {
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
		return ws.Lock(func() error {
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
	if err := ws.Prepare(); err != nil {
		return err
	}

	return ws.Lock(func() error {
		added := make([]string, len(targets))
		for i, t := range targets {
			added[i] = t.addedName()
		}
		if err := ws.CheckCopied(added); err != nil {
			return err
		}
		attachReaders(ws, targets)
		return runExport(cfg, targets, multi, opts, infoW)
	})
}
