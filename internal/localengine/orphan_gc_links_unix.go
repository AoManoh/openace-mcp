//go:build !windows

package localengine

import (
	"io/fs"
	"syscall"
)

// fileLinkCount 返回文件的硬链接数；取不到时按 1 计。
func fileLinkCount(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}
