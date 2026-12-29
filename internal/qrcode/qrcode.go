// Package qrcode draws the pairing code of an iPhone in a terminal: QR version 9, error correction M.
package qrcode

import (
	"fmt"
	"strings"
)

const (
	size           = 53 // Version 9: 17 + 4*9
	maxBytes       = 180
	dataCodewords  = 182 // Version 9-M: 3*36 + 2*37
	ecCodewords    = 22  // Version 9-M: 22 EC codewords per block
	totalCodewords = 292 // 182 + 5*22
	quietZone      = 4
	version9Info   = 0x09a99 // BCH(18,6) for version 9
	// Fixed palette entries: terminal themes recolour the 16 basic ones.
	blackOnWhite = "\x1b[38;5;16;48;5;231m"
)

// Encode returns the modules of a QR code for text, true = dark, [row][column], without the quiet zone.
func Encode(text string) ([][]bool, error) {
	if len(text) > maxBytes {
		return nil, fmt.Errorf("qrcode: text length %d exceeds maximum %d bytes", len(text), maxBytes)
	}
	base, fn := buildBaseMatrix(buildCodewords(text))

	var best [size][size]bool
	bestPenalty := -1
	for mask := range 8 {
		cand := applyMask(base, fn, mask)
		placeFormat(&cand, formatBits(mask))
		if p := penalty(&cand); bestPenalty < 0 || p < bestPenalty {
			bestPenalty = p
			best = cand
		}
	}

	out := make([][]bool, size)
	for r := range size {
		row := make([]bool, size)
		copy(row, best[r][:])
		out[r] = row
	}
	return out, nil
}

// Terminal renders modules with a quiet zone, two rows per line, in black on
// white whatever the colours of the terminal are.
func Terminal(modules [][]bool) string {
	if len(modules) == 0 {
		return ""
	}
	h, w := len(modules), len(modules[0])
	totalH, totalW := h+2*quietZone, w+2*quietZone
	at := func(r, c int) int {
		mr, mc := r-quietZone, c-quietZone
		if mr >= 0 && mr < h && mc >= 0 && mc < w && modules[mr][mc] {
			return 1
		}
		return 0
	}
	blocks := [4]rune{' ', '▄', '▀', '█'}

	var b strings.Builder
	for r := 0; r < totalH; r += 2 {
		b.WriteString(blackOnWhite)
		for c := range totalW {
			b.WriteRune(blocks[at(r, c)<<1|at(r+1, c)])
		}
		b.WriteString("\x1b[0m\n")
	}
	return b.String()
}

func buildCodewords(text string) [totalCodewords]byte {
	var data [dataCodewords]byte
	n := len(text)
	// Byte mode (0100), 8-bit length, payload, and 4-bit terminator (0000) align to a whole byte.
	data[0] = 0x40 | byte(n>>4)
	data[1] = byte(n&0x0f) << 4
	for i := range n {
		data[1+i] |= text[i] >> 4
		data[2+i] = text[i] << 4
	}
	pad := [2]byte{0xec, 0x11}
	for i := 2 + n; i < dataCodewords; i++ {
		data[i] = pad[(i-(2+n))&1]
	}

	gen := rsGenerator(ecCodewords)
	var dataBlocks [5][]byte
	var ecBlocks [5][ecCodewords]byte
	off := 0
	for i, bl := range [5]int{36, 36, 36, 37, 37} {
		dataBlocks[i] = data[off : off+bl]
		ecBlocks[i] = rsRemainder(dataBlocks[i], gen)
		off += bl
	}

	var out [totalCodewords]byte
	pos := 0
	for i := range 37 {
		for b := range 5 {
			if i < len(dataBlocks[b]) {
				out[pos] = dataBlocks[b][i]
				pos++
			}
		}
	}
	for i := range ecCodewords {
		for b := range 5 {
			out[pos] = ecBlocks[b][i]
			pos++
		}
	}
	return out
}

func gfMul(a, b byte) byte {
	var p byte
	for range 8 {
		if b&1 != 0 {
			p ^= a
		}
		hi := a & 0x80
		a <<= 1
		if hi != 0 {
			a ^= 0x1d // x^8 + x^4 + x^3 + x^2 + 1
		}
		b >>= 1
	}
	return p
}

func rsGenerator(n int) []byte {
	gen := []byte{1}
	root := byte(1)
	for range n {
		next := make([]byte, len(gen)+1)
		for i, c := range gen {
			next[i] ^= c
			next[i+1] ^= gfMul(c, root)
		}
		gen = next
		root = gfMul(root, 2)
	}
	return gen
}

func rsRemainder(data, gen []byte) [ecCodewords]byte {
	var rem [ecCodewords]byte
	for _, b := range data {
		factor := b ^ rem[0]
		copy(rem[:], rem[1:])
		rem[ecCodewords-1] = 0
		for i := range ecCodewords {
			rem[i] ^= gfMul(gen[i+1], factor)
		}
	}
	return rem
}

func buildBaseMatrix(cw [totalCodewords]byte) (mod, fn [size][size]bool) {
	for _, o := range [3][2]int{{0, 0}, {0, size - 7}, {size - 7, 0}} {
		for dr := -1; dr <= 7; dr++ {
			for dc := -1; dc <= 7; dc++ {
				r, c := o[0]+dr, o[1]+dc
				if r < 0 || r >= size || c < 0 || c >= size {
					continue
				}
				fn[r][c] = true
				in := dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6
				mod[r][c] = in && (dr == 0 || dr == 6 || dc == 0 || dc == 6 || (dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4))
			}
		}
	}
	for _, cr := range [3]int{6, 26, 46} {
		for _, cc := range [3]int{6, 26, 46} {
			if (cr == 6 && cc == 6) || (cr == 6 && cc == 46) || (cr == 46 && cc == 6) {
				continue
			}
			for dr := -2; dr <= 2; dr++ {
				for dc := -2; dc <= 2; dc++ {
					fn[cr+dr][cc+dc] = true
					mod[cr+dr][cc+dc] = (dr == 0 && dc == 0) || dr == -2 || dr == 2 || dc == -2 || dc == 2
				}
			}
		}
	}
	for i := 8; i < size-8; i++ {
		fn[6][i], mod[6][i] = true, i%2 == 0
		fn[i][6], mod[i][6] = true, i%2 == 0
	}
	fn[size-8][8], mod[size-8][8] = true, true
	for i := range 9 {
		fn[8][i], fn[i][8] = true, true
	}
	for i := size - 8; i < size; i++ {
		fn[8][i], fn[i][8] = true, true
	}
	for i := range 18 {
		bit := (version9Info>>i)&1 != 0
		a, b := size-11+i%3, i/3
		fn[a][b], mod[a][b] = true, bit
		fn[b][a], mod[b][a] = true, bit
	}

	bitIdx, up := 0, true
	for col := size - 1; col > 0; col -= 2 {
		if col == 6 {
			col--
		}
		for step := range size {
			r := step
			if up {
				r = size - 1 - step
			}
			for dc := range 2 {
				if c := col - dc; !fn[r][c] {
					mod[r][c] = (cw[bitIdx/8]>>(7-bitIdx%8))&1 != 0
					bitIdx++
				}
			}
		}
		up = !up
	}
	return mod, fn
}

func formatBits(mask int) uint16 {
	data := uint16(mask & 7) // EC level M = 00
	d := data << 10
	for i := 4; i >= 0; i-- {
		if d&(1<<(i+10)) != 0 {
			d ^= 0x537 << i
		}
	}
	return ((data << 10) | d) ^ 0x5412
}

func placeFormat(mod *[size][size]bool, bits uint16) {
	bit := func(i int) bool { return (bits>>i)&1 != 0 }
	for i := range 6 {
		mod[8][i] = bit(14 - i)
		mod[i][8] = bit(i)
	}
	mod[8][7], mod[8][8], mod[7][8] = bit(8), bit(7), bit(6)
	for i := range 7 {
		mod[size-1-i][8] = bit(14 - i)
	}
	for i := range 8 {
		mod[8][size-8+i] = bit(7 - i)
	}
}

func applyMask(base, fn [size][size]bool, mask int) [size][size]bool {
	for r := range size {
		for c := range size {
			if fn[r][c] {
				continue
			}
			var flip bool
			switch mask {
			case 0:
				flip = (r+c)%2 == 0
			case 1:
				flip = r%2 == 0
			case 2:
				flip = c%3 == 0
			case 3:
				flip = (r+c)%3 == 0
			case 4:
				flip = (r/2+c/3)%2 == 0
			case 5:
				flip = (r*c)%2+(r*c)%3 == 0
			case 6:
				flip = ((r*c)%2+(r*c)%3)%2 == 0
			case 7:
				flip = ((r+c)%2+(r*c)%3)%2 == 0
			}
			if flip {
				base[r][c] = !base[r][c]
			}
		}
	}
	return base
}

func penalty(mod *[size][size]bool) int {
	score := 0
	for i := range size {
		for dir := range 2 {
			run := 1
			var prev bool
			var win uint16
			for j := range size {
				cur := mod[i][j]
				if dir == 1 {
					cur = mod[j][i]
				}
				if j > 0 {
					if cur == prev {
						run++
					} else {
						if run >= 5 {
							score += run - 2
						}
						run = 1
					}
				}
				prev = cur
				win = (win << 1) & 0x7ff
				if cur {
					win |= 1
				}
				if j >= 10 && (win == 0x05d || win == 0x5d0) {
					score += 40
				}
			}
			if run >= 5 {
				score += run - 2
			}
		}
	}
	for r := range size - 1 {
		for c := range size - 1 {
			v := mod[r][c]
			if mod[r][c+1] == v && mod[r+1][c] == v && mod[r+1][c+1] == v {
				score += 3
			}
		}
	}
	dark := 0
	for r := range size {
		for c := range size {
			if mod[r][c] {
				dark++
			}
		}
	}
	diff := 20*dark - 10*size*size
	if diff < 0 {
		diff = -diff
	}
	return score + (diff/(size*size))*10
}
