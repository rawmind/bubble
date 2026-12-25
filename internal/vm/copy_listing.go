package vm

import (
	"errors"

	"bubble/internal/config"
)

var saveCopyListing = func(lock workspaceLock, vmName string, cfg config.Config, dest, recordDir string) error {
	err := listIntoRecord(recordDir, copyReader(lock, vmName, cfg, dest))
	if errors.Is(err, errJailInterrupted) {
		return err
	}
	if err != nil {
		warnNoListing(workspaceNoticeWriter, err)
	}
	return nil
}
