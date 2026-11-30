package sprites

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

// MaxNameLen is the longest Sprite name Understudy creates. The platform's
// real limit is unverified (V-15); 63 is the DNS label limit the Sprite URL
// has to fit in.
const MaxNameLen = 63

const standbySuffix = "-understudy"

// maxStandbyTries bounds the -2, -3, … search so a broken List can't spin.
const maxStandbyTries = 50

// FitName joins base and suffix. If the result is longer than MaxNameLen,
// base is cut and an 8-hex hash of the full base is added, so two long names
// that share a prefix still get different, stable results.
func FitName(base, suffix string) string {
	if len(base)+len(suffix) <= MaxNameLen {
		return base + suffix
	}
	sum := sha256.Sum256([]byte(base))
	hash := hex.EncodeToString(sum[:])[:8]
	keep := MaxNameLen - len(suffix) - len(hash) - 1
	if keep < 1 {
		keep = 1
	}
	if keep > len(base) {
		keep = len(base)
	}
	cut := strings.TrimRight(base[:keep], "-")
	return cut + "-" + hash + suffix
}

// StandbyName returns the n-th standby candidate for a watched Sprite:
// n=1 is "<name>-understudy", n≥2 is "<name>-understudy-<n>" (E12).
func StandbyName(name string, n int) string {
	if n <= 1 {
		return FitName(name, standbySuffix)
	}
	return FitName(name, fmt.Sprintf("%s-%d", standbySuffix, n))
}

// standbyOf matches a name that is already a standby name, so a standby
// that took over gets mason-understudy-2 as its own standby rather than
// mason-understudy-understudy.
var standbyOf = regexp.MustCompile(`-understudy(-[0-9]+)?$`)

// BaseName strips every trailing -understudy or -understudy-N, so a chain
// of step-ins keeps names like mason-understudy-3.
func BaseName(name string) string {
	for {
		base := standbyOf.ReplaceAllString(name, "")
		if base == "" || base == name {
			return name
		}
		name = base
	}
}

// PickStandbyName returns the first standby candidate for which taken is
// false. Candidates are built from BaseName(name).
func PickStandbyName(name string, taken func(string) (bool, error)) (string, error) {
	name = BaseName(name)
	for n := 1; n <= maxStandbyTries; n++ {
		cand := StandbyName(name, n)
		t, err := taken(cand)
		if err != nil {
			return "", err
		}
		if !t {
			return cand, nil
		}
	}
	return "", fmt.Errorf("no free standby name for %s after %d tries", name, maxStandbyTries)
}

// FreeStandbyName picks a standby name no existing Sprite uses. It checks
// with a prefix-filtered List instead of Get, because a Get on a sleeping
// Sprite may wake it (V-17).
func (c *Client) FreeStandbyName(ctx context.Context, name string) (string, error) {
	return PickStandbyName(name, func(cand string) (bool, error) {
		res, err := c.List(ctx, ListOptions{Prefix: cand, MaxResults: 50})
		if err != nil {
			return false, err
		}
		for _, s := range res.Sprites {
			if s.Name == cand {
				return true, nil
			}
		}
		return false, nil
	})
}

// DrillName returns "understudy-drill-<name>-<yyyymmddhhmm>" in UTC,
// shortened with a hash when too long. The result always passes IsDrillName
// for a valid Sprite name.
func DrillName(name string, at time.Time) string {
	return FitName(proto.DrillPrefix+name, "-"+at.UTC().Format("200601021504"))
}
