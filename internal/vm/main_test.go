package vm

import (
	"os"
	"runtime"
	"testing"

	"bubble/internal/copyrecord"
)

var defaultRecordedCopy = recordedCopy

func TestMain(m *testing.M) {
	defaultRecordedCopy = recordedCopy
	recordedCopy = func(_ copyrecord.Job, push func() ([]string, error)) error { _, err := push(); return err }
	if runtime.GOOS != "darwin" {
		runSysctlMemsize = func() ([]byte, error) { return []byte("34359738368\n"), nil }
	}
	os.Exit(m.Run())
}
