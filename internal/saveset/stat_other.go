//go:build !unix

package saveset

import "io/fs"

// Without Unix stat data every file is its own inode and owned by uid 0, so
// hardlinks are saved as separate files.
func ownershipOf(fs.FileInfo) ownership { return ownership{} }
