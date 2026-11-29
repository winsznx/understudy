package restore

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	"github.com/winsznx/understudy/internal/proto"
)

// ErrNoBase means the index has no base save to start from.
var ErrNoBase = errors.New("no base save to restore from")

// GapError reports a missing save in the sequence (E17). Restore applies
// everything up to LastSeq and stops there, because applying a later delta
// without the missing one would mix two different states of the tree.
type GapError struct {
	LastSeq int64
	Missing int64
}

func (e *GapError) Error() string {
	return fmt.Sprintf("save #%d is missing, so files were restored up to save #%d", e.Missing, e.LastSeq)
}

// Plan picks the saves to apply: the newest base save at or before until,
// then every delta after it in sequence. until <= 0 means the newest save.
// When a sequence number is missing, Plan returns the contiguous saves
// before it together with a GapError.
func Plan(idx proto.SaveIndex, until int64) ([]proto.IndexEntry, *GapError, error) {
	saves := slices.Clone(idx.Saves)
	slices.SortFunc(saves, func(a, b proto.IndexEntry) int { return cmp.Compare(a.Seq, b.Seq) })
	base := -1
	for i, s := range saves {
		if i > 0 && saves[i-1].Seq == s.Seq {
			return nil, nil, fmt.Errorf("save #%d appears twice in the index", s.Seq)
		}
		switch s.Kind {
		case proto.SaveBase, proto.SaveDelta, proto.SaveEmergency:
		default:
			return nil, nil, fmt.Errorf("save #%d has unknown kind %q", s.Seq, s.Kind)
		}
		if until > 0 && s.Seq > until {
			break
		}
		if s.Kind == proto.SaveBase {
			base = i
		}
	}
	if base < 0 {
		return nil, nil, ErrNoBase
	}
	plan := []proto.IndexEntry{saves[base]}
	next := saves[base].Seq + 1
	for _, s := range saves[base+1:] {
		if s.Seq != next {
			if until <= 0 || next <= until {
				return plan, &GapError{LastSeq: next - 1, Missing: next}, nil
			}
			break
		}
		if until > 0 && s.Seq > until {
			break
		}
		plan = append(plan, s)
		next++
	}
	return plan, nil, nil
}
