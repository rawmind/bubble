package exporttest

import (
	"fmt"
	"io/fs"
	"syscall"
)

func statTimes(info fs.FileInfo) (string, string) {
	st := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d.%09d", st.Mtimespec.Sec, st.Mtimespec.Nsec), fmt.Sprintf("%d.%09d", st.Ctimespec.Sec, st.Ctimespec.Nsec)
}
