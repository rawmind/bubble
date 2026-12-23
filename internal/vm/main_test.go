package vm

import (
	"os"
	"testing"
)

var defaultRecordedCopy = recordedCopy

func TestMain(m *testing.M) {
	defaultRecordedCopy = recordedCopy
	recordedCopy = func(_ copyJob, push func() ([]string, error)) error { _, err := push(); return err }
	os.Exit(m.Run())
}
