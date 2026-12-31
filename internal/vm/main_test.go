package vm

import (
	"io"
	"os"
	"runtime"
	"sync/atomic"
	"testing"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
)

var defaultRecordedCopy = recordedCopy

var defaultSaveCopyListing = saveCopyListing

var realWatchSandbox = watchSandbox

var realRemoveWatch = removeWatch

func TestMain(m *testing.M) {
	stopLeftoverCompose = func(string, string) error { return nil }
	watchSandbox = func(string, config.Config, string) string { return "" }
	removeWatch = func(string, config.Config) error { return nil }
	defaultRecordedCopy = recordedCopy
	defaultSaveCopyListing = saveCopyListing
	recordedCopy = func(_ copyrecord.Job, push func() ([]string, error)) error { _, err := push(); return err }
	saveCopyListing = func(workspaceLock, string, config.Config, string, string) error { return nil }
	stopLeftoverCopy = func(string, string) error { return nil }
	stopLeftoverBuild = func(string, string) error { return nil }
	settleComposePaths = func(string, string) error { return nil }
	dropComposePaths = func(string, string) error { return nil }
	refreshComposePaths = func(string, config.Config) error { return nil }
	claimComposeVolumes = func(string, string, string, composeDoc) error { return nil }
	warnMissingCopyRecords = func(io.Writer, config.Config) {}
	if runtime.GOOS != "darwin" {
		runSysctlMemsize = func() ([]byte, error) { return []byte("34359738368\n"), nil }
	}
	os.Exit(m.Run())
}

func lockFor(cfg config.Config) workspaceLock {
	held := new(atomic.Bool)
	held.Store(true)
	return workspaceLock{sandboxDir: cfg.SandboxDir, held: held}
}
