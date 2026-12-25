package exporttest

import (
	"fmt"
	"io/fs"
	"syscall"
)

func statTimes(info fs.FileInfo) (string, string) {
	st := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d.%09d", st.Mtim.Sec, st.Mtim.Nsec), fmt.Sprintf("%d.%09d", st.Ctim.Sec, st.Ctim.Nsec)
}
