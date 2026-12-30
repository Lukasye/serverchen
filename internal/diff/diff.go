package diff

import (
	"slices"
	"strings"
)

// Line is one line of a diff. Op is " " (unchanged), "-" (removed), "+" (added) or "\" (a note about the line above).
type Line struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

// Hunk is a run of changed lines with some unchanged ones around them. The starts are 1-based line numbers.
type Hunk struct {
	OldStart int    `json:"oldStart"`
	NewStart int    `json:"newStart"`
	Lines    []Line `json:"lines"`
}

const (
	contextLines = 3
	// Finding the shortest diff takes memory in the square of the number of changed lines: about 4 MB here.
	// Beyond that the changed part is shown as removed and added as a whole, which is still correct.
	maxEdits = 1000
)

func SplitLines(s string) []string {
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// diff compares two texts line by line.
func Hunks(from, to string) []Hunk {
	a, b := SplitLines(from), SplitLines(to)
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	post := 0
	for post < len(a)-pre && post < len(b)-pre && a[len(a)-1-post] == b[len(b)-1-post] {
		post++
	}
	all := mark(" ", a[:pre])
	all = append(all, shortestEdit(a[pre:len(a)-post], b[pre:len(b)-post])...)
	all = append(all, mark(" ", a[len(a)-post:])...)
	return group(all)
}

func mark(op string, lines []string) []Line {
	out := make([]Line, len(lines))
	for i, l := range lines {
		out[i] = Line{op, l}
	}
	return out
}

// shortestEdit is the greedy algorithm from Myers, "An O(ND) Difference Algorithm and Its Variations".
func shortestEdit(a, b []string) []Line {
	limit := min(len(a)+len(b), maxEdits)
	mid := limit + 1
	v := make([]int32, 2*limit+3) // v[mid+k] is the furthest x reached on diagonal k = x - y
	var trace [][]int32           // trace[d] is v[-d..d] as it was before step d
	// from returns the diagonal that step d comes from to reach diagonal k.
	from := func(v []int32, mid, d, k int) int {
		if k == -d || (k != d && v[mid+k-1] < v[mid+k+1]) {
			return k + 1
		}
		return k - 1
	}
	for d := 0; d <= limit; d++ {
		trace = append(trace, slices.Clone(v[mid-d:mid+d+1]))
		for k := -d; k <= d; k += 2 {
			p := from(v, mid, d, k)
			x := int(v[mid+p])
			if p < k {
				x++
			}
			y := x - k
			for x < len(a) && y < len(b) && a[x] == b[y] {
				x, y = x+1, y+1
			}
			v[mid+k] = int32(x)
			if x < len(a) || y < len(b) {
				continue
			}
			// Reached the end: walk back to the start.
			var out []Line
			for ; d > 0; d-- {
				p := from(trace[d], d, d, x-y)
				px := int(trace[d][d+p])
				py := px - p
				for x > px && y > py {
					x, y = x-1, y-1
					out = append(out, Line{" ", a[x]})
				}
				if x > px {
					out = append(out, Line{"-", a[px]})
				} else {
					out = append(out, Line{"+", b[py]})
				}
				x, y = px, py
			}
			for x > 0 {
				x--
				out = append(out, Line{" ", a[x]})
			}
			slices.Reverse(out)
			return out
		}
	}
	return append(mark("-", a), mark("+", b)...)
}

// group cuts the long unchanged runs out of a full diff.
func group(all []Line) []Hunk {
	out := []Hunk{}
	oldLine, newLine := 1, 1 // line numbers of all[i]
	end := 0                 // all[:end] is already in a hunk
	for i, l := range all {
		if l.Op != " " {
			start := max(i-contextLines, end)
			if len(out) == 0 || start > end {
				out = append(out, Hunk{OldStart: oldLine - (i - start), NewStart: newLine - (i - start)})
			}
			h := &out[len(out)-1]
			for ; start <= i; start++ {
				h.Lines = appendLine(h.Lines, all[start])
			}
			end = i + 1
		} else if len(out) > 0 && i == end && trailing(all, i) {
			h := &out[len(out)-1]
			h.Lines = appendLine(h.Lines, l)
			end = i + 1
		}
		if l.Op != "+" {
			oldLine++
		}
		if l.Op != "-" {
			newLine++
		}
	}
	return out
}

// trailing reports whether the unchanged line i is close enough below a change to be shown with it.
func trailing(all []Line, i int) bool {
	for j := i - 1; j >= max(0, i-contextLines); j-- {
		if all[j].Op != " " {
			return true
		}
	}
	return false
}

func appendLine(lines []Line, l Line) []Line {
	text, complete := strings.CutSuffix(l.Text, "\n")
	lines = append(lines, Line{l.Op, text})
	if !complete {
		lines = append(lines, Line{`\`, "No newline at end of file"})
	}
	return lines
}
