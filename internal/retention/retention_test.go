package retention

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

func base(seq int64, st Status) Save {
	return Save{Seq: seq, Kind: proto.SaveBase, BaseSeq: seq, Status: st}
}

func delta(seq, baseSeq int64, st Status) Save {
	return Save{Seq: seq, Kind: proto.SaveDelta, BaseSeq: baseSeq, Status: st}
}

func TestPrune(t *testing.T) {
	cases := []struct {
		name  string
		saves []Save
		want  []int64
	}{
		{"nothing saved", nil, nil},
		{"one base keeps everything", []Save{base(1, Complete), delta(2, 1, Complete), delta(3, 1, Failed)}, nil},
		{"two bases keep everything", []Save{base(1, Complete), delta(2, 1, Complete), base(3, Complete), delta(4, 3, Complete)}, nil},
		{"three bases drop the oldest chain",
			[]Save{base(1, Complete), delta(2, 1, Complete), delta(3, 1, Failed), base(4, Complete), delta(5, 4, Complete), base(6, Complete), delta(7, 6, Complete)},
			[]int64{1, 2, 3}},
		{"an uploading or failed base doesn't count as kept",
			[]Save{base(1, Complete), delta(2, 1, Complete), base(3, Complete), delta(4, 3, Complete), base(5, Failed), base(6, Uploading)},
			nil},
		{"already-pruned and in-flight saves are not returned",
			[]Save{base(1, Pruned), delta(2, 1, Pruned), delta(3, 1, Uploading), base(4, Complete), base(5, Complete), base(6, Complete)},
			[]int64{4}},
		{"emergency saves are pruned like deltas",
			[]Save{base(1, Complete), {Seq: 2, Kind: proto.SaveEmergency, BaseSeq: 1, Status: Complete}, base(3, Complete), base(4, Complete)},
			[]int64{1, 2}},
		{"input order doesn't matter",
			[]Save{base(6, Complete), delta(2, 1, Complete), base(4, Complete), base(1, Complete)},
			[]int64{1, 2}},
	}
	for _, c := range cases {
		if got := Prune(c.saves); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: Prune = %v, want %v", c.name, got, c.want)
		}
	}
}

// randomHistory builds a plausible save history: seqs mostly contiguous,
// the first save a base, later bases at random, any status anywhere.
func randomHistory(rng *rand.Rand) []Save {
	n := rng.IntN(60)
	var saves []Save
	var seq, curBase int64
	statuses := []Status{Complete, Complete, Complete, Complete, Failed, Uploading, Pruned}
	for i := 0; i < n; i++ {
		seq += 1 + int64(rng.IntN(10)/9)
		st := statuses[rng.IntN(len(statuses))]
		kind := proto.SaveDelta
		switch {
		case i == 0 || rng.IntN(6) == 0:
			kind = proto.SaveBase
			curBase = seq
		case rng.IntN(15) == 0:
			kind = proto.SaveEmergency
		}
		saves = append(saves, Save{Seq: seq, Kind: kind, BaseSeq: curBase, Status: st, Bytes: rng.Int64N(1 << 28)})
	}
	rng.Shuffle(len(saves), func(i, j int) { saves[i], saves[j] = saves[j], saves[i] })
	return saves
}

func TestPruneProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(2026, 1128))
	for iter := range 20_000 {
		saves := randomHistory(rng)
		pruned := Prune(saves)
		gone := map[int64]bool{}
		for _, q := range pruned {
			gone[q] = true
		}
		if !slices.IsSorted(pruned) {
			t.Fatalf("#%d: not ascending: %v", iter, pruned)
		}

		var newestAny, newestComplete int64 = -1, -1
		var completeBases []int64
		for _, s := range saves {
			if s.Kind != proto.SaveBase {
				continue
			}
			newestAny = max(newestAny, s.Seq)
			if s.Status == Complete {
				newestComplete = max(newestComplete, s.Seq)
				completeBases = append(completeBases, s.Seq)
			}
		}
		slices.Sort(completeBases)
		olderKept := int64(-1)
		if len(completeBases) >= 2 {
			olderKept = completeBases[len(completeBases)-2]
		}

		for _, s := range saves {
			switch {
			case gone[s.Seq] && s.Seq == newestAny:
				t.Fatalf("#%d: pruned the newest base %d", iter, s.Seq)
			case gone[s.Seq] && newestComplete >= 0 && s.Seq >= newestComplete:
				t.Fatalf("#%d: pruned %d, at or after the newest complete base %d", iter, s.Seq, newestComplete)
			case gone[s.Seq] && s.Seq >= olderKept:
				t.Fatalf("#%d: pruned %d, not older than the older kept base %d", iter, s.Seq, olderKept)
			case gone[s.Seq] && s.Status != Complete && s.Status != Failed:
				t.Fatalf("#%d: pruned %d with status %s", iter, s.Seq, s.Status)
			case olderKept >= 0 && s.Seq < olderKept && (s.Status == Complete || s.Status == Failed) && !gone[s.Seq]:
				t.Fatalf("#%d: kept %d although it's older than both kept bases", iter, s.Seq)
			}
		}
		if len(completeBases) < KeepBases && len(pruned) != 0 {
			t.Fatalf("#%d: pruned %v with only %d complete bases", iter, pruned, len(completeBases))
		}

		after := make([]Save, len(saves))
		copy(after, saves)
		for i := range after {
			if gone[after[i].Seq] {
				after[i].Status = Pruned
			}
		}
		if again := Prune(after); len(again) != 0 {
			t.Fatalf("#%d: second prune not empty: %v", iter, again)
		}
	}
}

func TestGaps(t *testing.T) {
	cases := []struct {
		name  string
		saves []Save
		want  []Gap
	}{
		{"none", []Save{base(1, Complete), delta(2, 1, Complete)}, nil},
		{"missing seq", []Save{base(1, Complete), delta(2, 1, Complete), delta(5, 1, Complete)}, []Gap{{3, 4}}},
		{"failed delta", []Save{base(1, Complete), delta(2, 1, Failed), delta(3, 1, Complete)}, []Gap{{2, 2}}},
		{"failed tail", []Save{base(1, Complete), delta(2, 1, Failed)}, []Gap{{2, 2}}},
		{"uploading tail is not a gap", []Save{base(1, Complete), delta(2, 1, Uploading)}, nil},
		{"abandoned upload is a gap", []Save{base(1, Complete), delta(2, 1, Uploading), delta(3, 1, Complete)}, []Gap{{2, 2}}},
		{"adjacent problems merge", []Save{base(1, Complete), delta(2, 1, Failed), delta(4, 1, Failed), delta(5, 1, Complete)}, []Gap{{2, 4}}},
		{"pruned history is ignored", []Save{base(1, Pruned), delta(2, 1, Pruned), base(4, Complete), delta(5, 4, Complete)}, nil},
	}
	for _, c := range cases {
		if got := Gaps(c.saves); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: Gaps = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestMustBaseAfterGap(t *testing.T) {
	cases := []struct {
		name  string
		saves []Save
		want  bool
	}{
		{"first save ever", nil, true},
		{"only failed base", []Save{base(1, Failed)}, true},
		{"base still uploading", []Save{base(1, Uploading)}, true},
		{"clean chain", []Save{base(1, Complete), delta(2, 1, Complete)}, false},
		{"delta failed after the newest base (E17)", []Save{base(1, Complete), delta(2, 1, Complete), delta(3, 1, Failed)}, true},
		{"missing seq after the newest base", []Save{base(1, Complete), delta(3, 1, Complete)}, true},
		{"gap healed by a promoted base", []Save{base(1, Complete), delta(2, 1, Failed), base(3, Complete), delta(4, 3, Complete)}, false},
		{"promoted base failed too", []Save{base(1, Complete), delta(2, 1, Failed), base(3, Failed)}, true},
	}
	for _, c := range cases {
		if got := MustBase(c.saves); got != c.want {
			t.Errorf("%s: MustBase = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestBaseDue(t *testing.T) {
	cases := []struct {
		awake time.Duration
		bytes int64
		want  bool
	}{
		{0, 0, false},
		{6*time.Hour - time.Second, 0, false},
		{6 * time.Hour, 0, true},
		{time.Hour, 1 << 30, false},
		{time.Hour, 1<<30 + 1, true},
	}
	for _, c := range cases {
		if got := BaseDue(c.awake, c.bytes); got != c.want {
			t.Errorf("BaseDue(%v, %d) = %v, want %v", c.awake, c.bytes, got, c.want)
		}
	}
}

func TestDeltaBytesAndNextKind(t *testing.T) {
	saves := []Save{
		{Seq: 1, Kind: proto.SaveBase, BaseSeq: 1, Status: Complete, Bytes: 5 << 30},
		{Seq: 2, Kind: proto.SaveDelta, BaseSeq: 1, Status: Complete, Bytes: 600 << 20},
		{Seq: 3, Kind: proto.SaveBase, BaseSeq: 3, Status: Complete, Bytes: 5 << 30},
		{Seq: 4, Kind: proto.SaveDelta, BaseSeq: 3, Status: Complete, Bytes: 600 << 20},
		{Seq: 5, Kind: proto.SaveEmergency, BaseSeq: 3, Status: Complete, Bytes: 300 << 20},
		{Seq: 6, Kind: proto.SaveDelta, BaseSeq: 3, Status: Uploading, Bytes: 900 << 20},
	}
	if got := DeltaBytesSinceBase(saves); got != 900<<20 {
		t.Fatalf("DeltaBytesSinceBase = %d, want %d", got, 900<<20)
	}
	if got := NextKind(saves[:5], time.Hour); got != proto.SaveDelta {
		t.Fatalf("NextKind under the limits = %s", got)
	}
	if got := NextKind(saves[:5], 6*time.Hour); got != proto.SaveBase {
		t.Fatalf("NextKind after 6 h awake = %s", got)
	}
	big := append(slices.Clone(saves[:5]), Save{Seq: 6, Kind: proto.SaveDelta, BaseSeq: 3, Status: Complete, Bytes: 200 << 20})
	if got := NextKind(big, time.Hour); got != proto.SaveBase {
		t.Fatalf("NextKind past 1 GiB of deltas = %s", got)
	}
	gap := append(slices.Clone(saves[:5]), Save{Seq: 6, Kind: proto.SaveDelta, BaseSeq: 3, Status: Failed})
	if got := NextKind(gap, time.Minute); got != proto.SaveBase {
		t.Fatalf("NextKind after a gap = %s", got)
	}
	if got := NextKind(nil, 0); got != proto.SaveBase {
		t.Fatalf("NextKind with no saves = %s", got)
	}
}
