package pack

import (
	"fmt"

	"github.com/winsznx/understudy/internal/proto"
)

// PartName returns the name of part (1-based) of a save split into total
// parts, relative to the Sprite's saves/ folder in Box (15.2, F4 AC1/AC2):
//
//	base-00000001/part-001.tar.zst   every base save, even with one part
//	00000002.tar.zst                 a delta or emergency save in one part
//	00000002/part-001.tar.zst        a delta or emergency save in several
func PartName(kind proto.SaveKind, seq int64, part, total int) string {
	switch {
	case kind == proto.SaveBase:
		return fmt.Sprintf("base-%08d/part-%03d.tar.zst", seq, part)
	case total == 1:
		return fmt.Sprintf("%08d.tar.zst", seq)
	default:
		return fmt.Sprintf("%08d/part-%03d.tar.zst", seq, part)
	}
}

// PartNames returns the names of every part of a save split into n parts.
func PartNames(kind proto.SaveKind, seq int64, n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = PartName(kind, seq, i+1, n)
	}
	return names
}
