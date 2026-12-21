package vm

import (
	"errors"

	"bubble/internal/config"
)

var ErrResetNeedsConfirmation = errors.New("bubble: error: resetting the sandbox workspace requires confirmation")

func guardAgainstLiveResetClobber(vmName string, cfg config.Config) error {
	for _, predicate := range livenessPredicates {
		live, err := predicate.live(vmName, cfg)
		if err != nil {
			return err
		}
		if live {
			return errors.New(predicate.refusal)
		}
	}
	return nil
}

func ResetWorkspace(vmName string, cfg config.Config, projectDir string, confirmed bool) error {
	session, err := acquireExclusiveSession(cfg)
	if errors.Is(err, errWorkspaceInUse) {
		return errors.New(resetSessionRefusal)
	}
	if err != nil {
		return err
	}
	defer session.release()

	if err := guardAgainstLiveResetClobber(vmName, cfg); err != nil {
		return err
	}

	if !confirmed {
		return ErrResetNeedsConfirmation
	}

	return withWorkspaceLock(cfg, func() error {
		if err := guardAgainstLiveResetClobber(vmName, cfg); err != nil {
			return err
		}
		return populateWorkspace(vmName, cfg, projectDir)
	})
}
