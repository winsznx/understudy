//go:build unix

package saveset

import (
	"io/fs"
	"syscall"
)

func ownershipOf(fi fs.FileInfo) ownership {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ownership{}
	}
	return ownership{
		uid:   int(st.Uid),
		gid:   int(st.Gid),
		id:    inode{dev: uint64(st.Dev), ino: uint64(st.Ino)},
		nlink: uint64(st.Nlink),
	}
}
