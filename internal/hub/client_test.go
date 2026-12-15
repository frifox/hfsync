package hub

import (
	"testing"
)

func TestMerge(t *testing.T) {
	a := []Model{{ID: "x", Downloads: 9, Trending: 1}, {ID: "y", Downloads: 3, Trending: 5}}
	b := []Model{{ID: "z", Downloads: 5, Trending: 3}, {ID: "y", Downloads: 3, Trending: 5}}
	for by, want := range map[string]string{"downloads": "xzy", "trendingScore": "yzx"} {
		got := ""
		for _, m := range merge([][]Model{a, b}, by) {
			got += m.ID
		}
		if got != want {
			t.Errorf("%s: %q, want %q", by, got, want)
		}
	}
}
