package vm

import (
	"errors"

	"bubble/internal/config"
	"bubble/internal/export"
)

var saveCopyListing = func(lock workspaceLock, vmName string, cfg config.Config, dest, recordDir string) error {
	err := export.SaveListing(recordDir, copyReader(lock, vmName, cfg, dest))
	if errors.Is(err, errJailInterrupted) {
		return err
	}
	if err != nil {
		export.WarnNoListing(workspaceNoticeWriter, err)
	}
	return nil
}
