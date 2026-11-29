// Package retention decides which saves in Box to delete, where the save
// chain has gaps, and when the next save must be a base (F4 AC5, AC6, E17).
//
// It is pure: the keeper hands it the save list from the store and acts on
// the answer. Deleting the wrong save would make a step-in restore nothing,
// so every rule here errs towards keeping.
package retention

import (
	"sort"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

// Status mirrors save.status in the keeper database.
type Status string

// Save statuses.
const (
	Uploading Status = "uploading"
	Complete  Status = "complete"
	Failed    Status = "failed"
	Pruned    Status = "pruned"
)

// KeepBases is how many complete base saves survive pruning (F4 AC6).
const KeepBases = 2

// Save is the part of a save record retention needs. Bytes is only read by
// DeltaBytesSinceBase.
type Save struct {
	Seq     int64
	Kind    proto.SaveKind
	BaseSeq int64
	Status  Status
	Bytes   int64
}

// Prune returns the seqs to delete, ascending: everything older than the
// older of the two newest complete bases. With fewer than two complete bases
// it returns nothing. Only complete or failed saves are returned; an upload
// still in flight is left for its writer to finish or fail, and pruned rows
// are already gone from Box. Because the cut-off is a complete base, the
// newest base and every save after the cut-off always survive.
func Prune(saves []Save) []int64 {
	cut, ok := oldestKeptBase(saves)
	if !ok {
		return nil
	}
	var out []int64
	for _, s := range saves {
		if s.Seq < cut && (s.Status == Complete || s.Status == Failed) {
			out = append(out, s.Seq)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func oldestKeptBase(saves []Save) (int64, bool) {
	var bases []int64
	for _, s := range saves {
		if s.Kind == proto.SaveBase && s.Status == Complete {
			bases = append(bases, s.Seq)
		}
	}
	if len(bases) < KeepBases {
		return 0, false
	}
	sort.Slice(bases, func(i, j int) bool { return bases[i] > bases[j] })
	return bases[KeepBases-1], true
}

// NewestCompleteBase returns the seq of the newest complete base save.
func NewestCompleteBase(saves []Save) (int64, bool) {
	var best int64
	found := false
	for _, s := range saves {
		if s.Kind == proto.SaveBase && s.Status == Complete && (!found || s.Seq > best) {
			best, found = s.Seq, true
		}
	}
	return best, found
}

// Gap is an inclusive range of seqs that a restore can't read through: the
// numbers are missing, the uploads failed, or an upload was abandoned (still
// "uploading" with a newer save after it, since the helper saves one at a
// time).
type Gap struct {
	From, To int64
}

// Gaps returns the gaps in the save history, ascending, ignoring pruned
// saves. A failed save at the end is a gap even though nothing follows it
// yet, because the next save would follow it.
func Gaps(saves []Save) []Gap {
	live := make([]Save, 0, len(saves))
	for _, s := range saves {
		if s.Status != Pruned {
			live = append(live, s)
		}
	}
	if len(live) == 0 {
		return nil
	}
	sort.Slice(live, func(i, j int) bool { return live[i].Seq < live[j].Seq })
	newest := live[len(live)-1].Seq

	var gaps []Gap
	add := func(from, to int64) {
		if n := len(gaps); n > 0 && gaps[n-1].To+1 >= from {
			gaps[n-1].To = max(gaps[n-1].To, to)
			return
		}
		gaps = append(gaps, Gap{From: from, To: to})
	}
	for i, s := range live {
		if i > 0 && s.Seq > live[i-1].Seq+1 {
			add(live[i-1].Seq+1, s.Seq-1)
		}
		switch {
		case s.Status == Failed:
			add(s.Seq, s.Seq)
		case s.Status == Uploading && s.Seq < newest:
			add(s.Seq, s.Seq)
		}
	}
	return gaps
}

// MustBase reports whether the next save has to be a base: there is no
// complete base yet, or the chain after the newest complete base has a gap
// (E17), so deltas on top of it could never be restored.
func MustBase(saves []Save) bool {
	base, ok := NewestCompleteBase(saves)
	if !ok {
		return true
	}
	for _, g := range Gaps(saves) {
		if g.To > base {
			return true
		}
	}
	return false
}

// DeltaBytesSinceBase sums the bytes of complete deltas and emergency saves
// after the newest complete base.
func DeltaBytesSinceBase(saves []Save) int64 {
	base, ok := NewestCompleteBase(saves)
	var total int64
	for _, s := range saves {
		if s.Kind != proto.SaveBase && s.Status == Complete && (!ok || s.Seq > base) {
			total += s.Bytes
		}
	}
	return total
}

// BaseDue reports whether a scheduled base is due (F4 AC5): 6 h of awake
// time since the last base, or more than 1 GiB of deltas on top of it.
// Awake time rather than wall time, because a Sprite that slept all week has
// produced no deltas worth folding.
func BaseDue(awakeSinceBase time.Duration, deltaBytesSinceBase int64) bool {
	return awakeSinceBase >= proto.BaseEveryAwake || deltaBytesSinceBase > proto.BaseAfterDeltaBytes
}

// NextKind is the kind the next scheduled save should be: a base if the
// chain needs one (MustBase) or one is due (BaseDue), otherwise a delta.
func NextKind(saves []Save, awakeSinceBase time.Duration) proto.SaveKind {
	if MustBase(saves) || BaseDue(awakeSinceBase, DeltaBytesSinceBase(saves)) {
		return proto.SaveBase
	}
	return proto.SaveDelta
}
