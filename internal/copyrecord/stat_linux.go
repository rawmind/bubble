package copyrecord

import (
	"os"
	"syscall"
)

func stampOf(info os.FileInfo) statStamp {
	s := statStamp{size: info.Size(), mode: info.Mode()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		s.ino = st.Ino
		s.mtime = st.Mtim.Nano()
		s.ctime = st.Ctim.Nano()
	} else {
		s.mtime = info.ModTime().UnixNano()
	}
	return s
}

var fineTimestampFilesystems = map[uint32]bool{
	0xEF53:     true,
	0x58465342: true,
	0x9123683E: true,
	0x01021994: true,
	0x794C7630: true,
}

func coarseTimestamps(dir string) bool {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return true
	}
	return !fineTimestampFilesystems[uint32(st.Type)]
}
