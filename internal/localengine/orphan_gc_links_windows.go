//go:build windows

package localengine

import "io/fs"

// fileLinkCount 在 Windows 上按 1 计：FileInfo 不带链接数，本项目在 Windows
// 上也不为子树建立硬链接。
func fileLinkCount(fi fs.FileInfo) uint64 { return 1 }
