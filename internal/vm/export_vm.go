package vm

import (
	"errors"
	"fmt"
	"io"
	"slices"

	"bubble/internal/config"
	"bubble/internal/export"
)

var ensureExistingVM = EnsureExisting

type sandboxWorkspace struct {
	vmName    string
	cfg       config.Config
	guestHome string
	lock      workspaceLock
}

func ExportChanges(vmName string, cfg config.Config, projectDir string, opts export.Options) error {
	return export.Changes(&sandboxWorkspace{vmName: vmName, cfg: cfg}, cfg, projectDir, opts)
}

func (s *sandboxWorkspace) Prepare() error {
	if err := ensureExistingVM(s.vmName, s.cfg); err != nil {
		return err
	}
	if err := ensureShellImage(s.vmName, s.cfg); err != nil {
		return err
	}
	return s.findHome()
}

func (s *sandboxWorkspace) findHome() (err error) {
	s.guestHome, err = resolveGuestHome(s.vmName)
	return err
}

func (s *sandboxWorkspace) Lock(run func() error) error {
	return withWorkspaceLock(s.cfg, func(lock workspaceLock) error {
		s.lock = lock
		return run()
	})
}

func (s *sandboxWorkspace) Reader(repo string) export.Reader {
	if s.guestHome == "" {
		return func([]byte, string, func(io.Reader) error) error {
			return errors.New("bubble: error: the sandbox home directory is not known yet, so nothing was read")
		}
	}
	path := s.guestHome + "/" + workspaceRelPathFor(s.vmName, s.cfg)
	if repo != "" {
		path, _ = addedRepoPaths(s.guestHome, s.vmName, s.cfg, repo)
	}
	return copyReader(s.lock, s.vmName, s.cfg, path)
}

func (s *sandboxWorkspace) CheckCopied(repos []string) error {
	only := s.cfg
	only.AddedRepos = nil
	for _, name := range repos {
		if name == "" {
			if err := refuseUnfinishedWorkspace(s.vmName, s.cfg); err != nil {
				return err
			}
		}
	}
	for _, repo := range s.cfg.AddedRepos {
		if slices.Contains(repos, repo.Name) {
			only.AddedRepos = append(only.AddedRepos, repo)
		}
	}
	if len(only.AddedRepos) == 0 {
		return nil
	}
	states, err := probeAddedRepos(s.vmName, only)
	if err != nil {
		return err
	}
	for _, repo := range only.AddedRepos {
		if addedRepoNeedsCopy(repo, states[repo.Name]) {
			return fmt.Errorf("bubble: error: repo %s is not fully copied into the sandbox, so there is nothing reliable to export from it — run `bubble shell` to finish copying it, or `bubble export --repo <name>` for another repo, then re-run", repo.Name)
		}
	}
	return nil
}
