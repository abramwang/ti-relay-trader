package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestHuaxinQueryReviewRequiresExplicitReadScope(t *testing.T) {
	base := "-config not-used -account 00000000 -trade-date 2026-12-22"
	for _, args := range []string{"", base + " -execute", base + " -account other", base + " -profile x -profile y", base + " extra", strings.Replace(base, "12-22", "02-30", 1)} {
		var out bytes.Buffer
		err := runHuaxinQueryReview(strings.Fields(args), &out)
		if err == nil || !strings.HasPrefix(err.Error(), "usage:") || out.Len() != 0 {
			t.Fatal(args, err, out.String())
		}
	}
}
