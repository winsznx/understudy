package main

import (
	"errors"
	"testing"

	"github.com/winsznx/understudy/internal/sprites"
)

func TestCheckTargetRefuses(t *testing.T) {
	demo := &sprites.Sprite{Name: "demo-1", Labels: []string{"understudy-demo", "understudy-watched"}}
	cases := []struct {
		name      string
		confirmed bool
		s         *sprites.Sprite
		ok        bool
	}{
		{"demo with flag", true, demo, true},
		{"demo without flag", false, demo, false},
		{"real Sprite", true, &sprites.Sprite{Name: "mason", Labels: []string{"understudy-watched"}}, false},
		{"no labels", true, &sprites.Sprite{Name: "mason"}, false},
		{"keeper labelled demo", true, &sprites.Sprite{Name: "understudy-keeper", Labels: []string{"understudy-demo", "understudy-keeper"}}, false},
		{"nil", true, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkTarget(tc.confirmed, tc.s)
			if tc.ok && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !tc.ok && !errors.Is(err, errRefused) {
				t.Fatalf("allowed, err = %v", err)
			}
		})
	}
}

func TestStressRefusesWithoutFlag(t *testing.T) {
	if err := cmdStress([]string{"--sprite", "demo-1"}); !errors.Is(err, errRefused) {
		t.Fatalf("err = %v", err)
	}
}
