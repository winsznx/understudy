package restore

import (
	"errors"
	"slices"
	"testing"

	"github.com/winsznx/understudy/internal/proto"
)

func index(saves ...proto.IndexEntry) proto.SaveIndex { return proto.SaveIndex{Saves: saves} }

func base(seq int64) proto.IndexEntry {
	return proto.IndexEntry{Seq: seq, Kind: proto.SaveBase, BaseSeq: seq}
}

func delta(seq, b int64) proto.IndexEntry {
	return proto.IndexEntry{Seq: seq, Kind: proto.SaveDelta, BaseSeq: b}
}

func seqs(plan []proto.IndexEntry) []int64 {
	out := make([]int64, len(plan))
	for i, s := range plan {
		out[i] = s.Seq
	}
	return out
}

func TestPlan(t *testing.T) {
	emergency := proto.IndexEntry{Seq: 4, Kind: proto.SaveEmergency, BaseSeq: 1}
	cases := []struct {
		name  string
		idx   proto.SaveIndex
		until int64
		want  []int64
		gap   *GapError
	}{
		{"base only", index(base(1)), 0, []int64{1}, nil},
		{"base and deltas", index(base(1), delta(2, 1), delta(3, 1)), 0, []int64{1, 2, 3}, nil},
		{"unsorted index", index(delta(3, 1), base(1), delta(2, 1)), 0, []int64{1, 2, 3}, nil},
		{"emergency counts as delta", index(base(1), delta(2, 1), delta(3, 1), emergency), 0, []int64{1, 2, 3, 4}, nil},
		{"gap stops at last contiguous", index(base(1), delta(2, 1), delta(3, 1), delta(5, 1), delta(6, 1)), 0, []int64{1, 2, 3}, &GapError{LastSeq: 3, Missing: 4}},
		{"gap right after base", index(base(1), delta(3, 1)), 0, []int64{1}, &GapError{LastSeq: 1, Missing: 2}},
		{"newest base wins", index(base(1), delta(2, 1), base(3), delta(4, 3)), 0, []int64{3, 4}, nil},
		{"gap before newest base is harmless", index(base(1), delta(3, 1), base(5), delta(6, 5)), 0, []int64{5, 6}, nil},
		{"until stops early", index(base(1), delta(2, 1), delta(3, 1)), 2, []int64{1, 2}, nil},
		{"until picks the older base", index(base(1), delta(2, 1), base(3), delta(4, 3)), 2, []int64{1, 2}, nil},
		{"gap inside until", index(base(1), delta(2, 1), delta(5, 1)), 4, []int64{1, 2}, &GapError{LastSeq: 2, Missing: 3}},
		{"gap beyond until", index(base(1), delta(2, 1), delta(5, 1)), 2, []int64{1, 2}, nil},
	}
	for _, c := range cases {
		plan, gap, err := Plan(c.idx, c.until)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !slices.Equal(seqs(plan), c.want) {
			t.Errorf("%s: plan %v, want %v", c.name, seqs(plan), c.want)
		}
		switch {
		case c.gap == nil && gap != nil:
			t.Errorf("%s: unexpected gap %v", c.name, gap)
		case c.gap != nil && (gap == nil || *gap != *c.gap):
			t.Errorf("%s: gap %v, want %v", c.name, gap, c.gap)
		}
	}
}

func TestPlanErrors(t *testing.T) {
	for name, c := range map[string]struct {
		idx   proto.SaveIndex
		until int64
		want  error
	}{
		"empty":             {index(), 0, ErrNoBase},
		"deltas only":       {index(delta(2, 1), delta(3, 1)), 0, ErrNoBase},
		"until before base": {index(base(5), delta(6, 5)), 4, ErrNoBase},
		"duplicate":         {index(base(1), delta(2, 1), delta(2, 1)), 0, nil},
		"unknown kind":      {index(base(1), proto.IndexEntry{Seq: 2, Kind: "full"}), 0, nil},
	} {
		_, _, err := Plan(c.idx, c.until)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: err %v, want %v", name, err, c.want)
		}
	}
}

func TestGapErrorMessage(t *testing.T) {
	err := error(&GapError{LastSeq: 212, Missing: 213})
	if got := err.Error(); got != "save #213 is missing, so files were restored up to save #212" {
		t.Fatalf("Error() = %q", got)
	}
}
