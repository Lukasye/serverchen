// Package qr is a minimal QR code encoder.
package qr

import (
	"errors"
	"fmt"
	"strings"
)

// A minimal QR code encoder for the TOTP setup page. It knows one shape only: version 6 (41x41 modules),
// error correction level L, byte mode, mask 0. That holds maxText bytes, enough for every otpauth URI we make.
// The terms are those of ISO/IEC 18004.
const (
	Size         = 41
	maxText      = 134
	numBlocks    = 2
	dataPerBlock = 68     // data codewords per block
	ecPerBlock   = 18     // error correction codewords per block
	formatInfo   = 0x77c4 // format information for level L with mask 0
)

func gfMul(a, b byte) (p byte) {
	for ; b > 0; b >>= 1 {
		if b&1 != 0 {
			p ^= a
		}
		carry := a&0x80 != 0
		a <<= 1
		if carry {
			a ^= 0x1d
		}
	}
	return p
}

// reedSolomon returns the error correction codewords of one block.
func reedSolomon(data []byte) []byte {
	gen := make([]byte, ecPerBlock) // the generator polynomial, without its leading 1
	gen[ecPerBlock-1] = 1
	root := byte(1)
	for range ecPerBlock {
		for i := range gen {
			gen[i] = gfMul(gen[i], root)
			if i+1 < ecPerBlock {
				gen[i] ^= gen[i+1]
			}
		}
		root = gfMul(root, 2)
	}
	rem := make([]byte, ecPerBlock)
	for _, d := range data {
		factor := d ^ rem[0]
		copy(rem, rem[1:])
		rem[ecPerBlock-1] = 0
		for i := range rem {
			rem[i] ^= gfMul(gen[i], factor)
		}
	}
	return rem
}

func codewords(text string) []byte {
	// Mode 4 (bytes), 8 bits of length, the text, 4 zero bits as the end, then padding.
	bits := []byte{0x40 | byte(len(text))>>4}
	last := byte(len(text))
	for _, c := range []byte(text) {
		bits = append(bits, last<<4|c>>4)
		last = c
	}
	bits = append(bits, last<<4)
	for pad := byte(0xec); len(bits) < numBlocks*dataPerBlock; pad ^= 0xec ^ 0x11 {
		bits = append(bits, pad)
	}
	var out []byte // the blocks, interleaved
	for i := range dataPerBlock {
		for b := range numBlocks {
			out = append(out, bits[b*dataPerBlock+i])
		}
	}
	var ec [numBlocks][]byte
	for b := range ec {
		ec[b] = reedSolomon(bits[b*dataPerBlock : (b+1)*dataPerBlock])
	}
	for i := range ecPerBlock {
		for b := range ec {
			out = append(out, ec[b][i])
		}
	}
	return out
}

type Grid [Size][Size]bool // [y][x], true is dark

func Encode(text string) (dark Grid, err error) {
	if len(text) > maxText {
		return dark, errors.New("text too long for the QR code")
	}
	var fixed Grid // modules that carry no data
	set := func(x, y int, on bool) {
		if x >= 0 && x < Size && y >= 0 && y < Size {
			dark[y][x], fixed[y][x] = on, true
		}
	}
	for i := range Size { // timing patterns
		set(6, i, i%2 == 0)
		set(i, 6, i%2 == 0)
	}
	// square draws rings around a center: a finder pattern with its light border, or the alignment pattern.
	square := func(cx, cy, r int, light ...int) {
		for dy := -r; dy <= r; dy++ {
			for dx := -r; dx <= r; dx++ {
				ring := max(dx, -dx, dy, -dy)
				on := true
				for _, l := range light {
					on = on && ring != l
				}
				set(cx+dx, cy+dy, on)
			}
		}
	}
	square(3, 3, 4, 2, 4)
	square(Size-4, 3, 4, 2, 4)
	square(3, Size-4, 4, 2, 4)
	square(34, 34, 2, 1)

	bit := func(i int) bool { return formatInfo>>i&1 != 0 }
	for i := range 6 {
		set(8, i, bit(i))
		set(5-i, 8, bit(9+i))
	}
	set(8, 7, bit(6))
	set(8, 8, bit(7))
	set(7, 8, bit(8))
	for i := range 8 {
		set(Size-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		set(8, Size-15+i, bit(i))
	}
	set(8, Size-8, true)

	// Data goes in columns two wide, from the right, alternately up and down.
	data, n := codewords(text), 0
	for right := Size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5 // skip the timing column
		}
		for v := range Size {
			y := v
			if (right+1)&2 == 0 {
				y = Size - 1 - v
			}
			for x := right; x > right-2; x-- {
				if fixed[y][x] {
					continue
				}
				on := n < 8*len(data) && data[n/8]>>(7-n%8)&1 != 0
				n++
				dark[y][x] = on != ((x+y)%2 == 0) // mask 0
			}
		}
	}
	return dark, nil
}

// SVGPath draws the dark modules as the path of an SVG that is Size units wide.
func (g Grid) SVGPath() string {
	var b strings.Builder
	for y, row := range g {
		for x := 0; x < Size; x++ {
			w := 0
			for x+w < Size && row[x+w] {
				w++
			}
			if w > 0 {
				fmt.Fprintf(&b, "M%d %dh%dv1h-%dz", x, y, w, w)
				x += w
			}
		}
	}
	return b.String()
}
