package main

import (
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

func TestDiffHunks(t *testing.T) {
	got := diff("1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n", "1\n2\n3\n4\nfive\n6\n7\n8\n9\n10\n11\n12")
	want := []Hunk{
		{2, 2, []DiffLine{{" ", "2"}, {" ", "3"}, {" ", "4"}, {"-", "5"}, {"+", "five"}, {" ", "6"}, {" ", "7"}, {" ", "8"}}},
		{9, 9, []DiffLine{{" ", "9"}, {" ", "10"}, {" ", "11"}, {"-", "12"}, {"+", "12"}, {`\`, "No newline at end of file"}}},
	}
	// The gap between both changes is exactly 6 lines, so they belong to one hunk.
	want = []Hunk{{2, 2, append(want[0].Lines, want[1].Lines...)}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if got := diff("a\n", "a\n"); len(got) != 0 {
		t.Errorf("equal texts differ: %+v", got)
	}
	far := diff("a\n"+strings.Repeat("x\n", 7)+"b\n", "A\n"+strings.Repeat("x\n", 7)+"B\n")
	if len(far) != 2 || far[1].OldStart != 6 || far[1].NewStart != 6 {
		t.Errorf("distant changes = %+v, want 2 hunks", far)
	}
}

// Whatever the inputs are, the diff must contain exactly both texts.
func TestDiffIsComplete(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	text := func(n, words int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = string(rune('a'+rnd.Intn(words))) + "\n"
		}
		return out
	}
	check := func(a, b []string) (changed int) {
		t.Helper()
		var from, to []string
		for _, l := range shortestEdit(a, b) {
			if l.Op != "+" {
				from = append(from, l.Text)
			}
			if l.Op != "-" {
				to = append(to, l.Text)
			}
			if l.Op != " " {
				changed++
			}
		}
		if strings.Join(from, "") != strings.Join(a, "") || strings.Join(to, "") != strings.Join(b, "") {
			t.Fatalf("diff of %q and %q is wrong", a, b)
		}
		return changed
	}
	for range 3000 {
		a, b := text(rnd.Intn(12), 3), text(rnd.Intn(12), 3)
		// The shortest edit keeps a longest common subsequence.
		lcs := make([][]int, len(a)+1)
		for i := range lcs {
			lcs[i] = make([]int, len(b)+1)
			for j := range lcs[i] {
				if i > 0 && j > 0 {
					lcs[i][j] = max(lcs[i-1][j], lcs[i][j-1])
					if a[i-1] == b[j-1] {
						lcs[i][j] = lcs[i-1][j-1] + 1
					}
				}
			}
		}
		if got, want := check(a, b), len(a)+len(b)-2*lcs[len(a)][len(b)]; got != want {
			t.Fatalf("diff of %q and %q has %d changes, want %d", a, b, got, want)
		}
	}
	check(text(5000, 26), text(5000, 26)) // too different: falls back to removing and adding everything
}
