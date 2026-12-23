package vm

import (
	"os"
	"testing"

	"bubble/internal/copyrecord"
)

var defaultRecordedCopy = recordedCopy

func TestMain(m *testing.M) {
	defaultRecordedCopy = recordedCopy
	recordedCopy = func(_ copyrecord.Job, push func() ([]string, error)) error { _, err := push(); return err }
	os.Exit(m.Run())
}
