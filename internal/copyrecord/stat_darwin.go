package copyrecord

import (
	"os"
	"syscall"
)

func stampOf(info os.FileInfo) statStamp {
	s := statStamp{size: info.Size(), mode: info.Mode()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		s.ino = st.Ino
		s.mtime = st.Mtimespec.Sec*1e9 + st.Mtimespec.Nsec
		s.ctime = st.Ctimespec.Sec*1e9 + st.Ctimespec.Nsec
	} else {
		s.mtime = info.ModTime().UnixNano()
	}
	return s
}

func coarseTimestamps(dir string) bool {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return true
	}
	var name []byte
	for _, c := range st.Fstypename {
		if c == 0 {
			break
		}
		name = append(name, byte(c))
	}
	return string(name) != "apfs"
}
