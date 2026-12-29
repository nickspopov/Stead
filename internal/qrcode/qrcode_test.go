package qrcode

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEncodeGolden(t *testing.T) {
	const payload = `{"v":1,"host":"192.168.1.23","port":7832,"pin":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=","invite":"BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB="}`
	got, err := Encode(payload)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}

	want := [53]string{
		"#######...#.#..#..####.#.###.###.#.......##...#######",
		"#.....#....###...##.##....#...#...##.#.#..##..#.....#",
		"#.###.#.###..##..#######.####...##..#.##.#.#..#.###.#",
		"#.###.#.#..###.#...#....#..#.##....#..#..##.#.#.###.#",
		"#.###.#.#.#.#..#.#.#..##########.......##.#...#.###.#",
		"#.....#.###...#.#.##.#..#...#....#.#..##..#...#.....#",
		"#######.#.#.#.#.#.#.#.#.#.#.#.#.#.#.#.#.#.#.#.#######",
		"........#..#.#.#........#...#.##.#..#..#...##........",
		"#.#####..#.##########..######......###....#...#####..",
		".#.#....#.#......#..##..########.#...#...###.#...#.##",
		"#....##...#..#######.#..#.....#...#.#..#....#.#..###.",
		"..###..#..###...####.####..#.#...#..#..#.#....##....#",
		".#.#.##.##..#####..#......#....#.#####.......#.######",
		".#..#.....#....####..#..#..#.#..#..###....##.#.....#.",
		"#.#.#.##..#.....#....#..##....#..#..#..#...#.##.##...",
		".###.#.##..##.#.#..#######...#..##..#...#.#..#..##.##",
		".##.####.#...#.##.#.#..##..#...#...##.##.##.#..##..#.",
		"..#.##.#.####.##...#.#..##.##.#.##.###.#####.......#.",
		"####..##..#.####.#...#.#.#.#.#......#..#..##.#..#.#..",
		"#.##.#.##...#..#....#..##..##.#..#...###..#.##..##.##",
		"##.##.#...##.##......#.#..##.###....#.#.#...#####..#.",
		"##..#..#.###.#...#.#...#.....###.#...#######...##..#.",
		"....#.#.##.#####..#.#..##.##..#...#.#...#.#.##..#.#..",
		".#.#........##.###...#..##...#.###.##..#..#...#..#...",
		"##########...#.#..#.##.######.......#.#..########..#.",
		"..#.#...#...##.#.##.###.#...###.#..##..##.#.#...#...#",
		"#.#.#.#.##.#####.#####..#.#.##.###..####.##.#.#.#.##.",
		".#..#...##..#.##..#.#...#...#.#...#.#..#.#..#...##.##",
		"#.##########.##.#..##...#####..##..###...#.##########",
		".##.#...#.###.###....#.....#.##.##...#...##.....#.#.#",
		"##..###.###.##..#.##.#..#..#..#####.#..#.#...#.......",
		".#####...#..#.##.#...#####....#..#..#..#..#.##..#..##",
		"##.##.#.#.##.#.#.####...#..#####.#####.......#.#.##..",
		"..##.#.#..##.#..#...##.###.#..#.#..###.##.##....#..#.",
		"##.#.##..##.#.#.##.###..#...###..#..#..#.#...#...#...",
		"#..#.#.##########....####.#...#.#.#.#..##.#.###.##.##",
		".##.#.##......#.##..#..###.......####.##.##.##.....#.",
		"###.#...####.#......##...####.#...####.#.##..##.#..#.",
		"##..#.###...##....#.#.#....#.#.###..#.....#....##.#..",
		".#...#.##..#.#..##...##.##....#....#......###.##.#.##",
		".#..#.##.#..#..#.#....#.##...###.##.##.#.....#..#..#.",
		".###.....####..#######.#...#.###.#.##....##....##..#.",
		"##.####.#.###....##.##..#..##.#...#..#.#..#.......#..",
		".##.......#.#...##..###.#.##.##.##..#..#.#.#.#..#....",
		"...#..#####...#.####....#####......#.#......########.",
		"........#.##...#....##..#...###........###..#...##..#",
		"#######....#####...#.#..#.#.#...##.#.###..#.#.#.#.##.",
		"#.....#.#..###..#.#.#..##...#.##.#..#..#..###...#..##",
		"#.###.#.#######...#.##.######....#####...#.######.##.",
		"#.###.#.##.##.#.##..#.......####.#...#...##..#..#....",
		"#.###.#.####....#.#..#.#.###..#..##.#..#.#.##########",
		"#.....#..##...#.#..#..#.#..#.#...#..#..##...#..##..#.",
		"#######.#.#....##.#...###.#.#..#.#####.#...###..###..",
	}

	if len(got) != 53 {
		t.Fatalf("rows = %d, want 53", len(got))
	}
	for r := range 53 {
		if len(got[r]) != 53 {
			t.Fatalf("row %d len = %d, want 53", r, len(got[r]))
		}
		var sb strings.Builder
		for c := range 53 {
			if got[r][c] {
				sb.WriteByte('#')
			} else {
				sb.WriteByte('.')
			}
		}
		if sb.String() != want[r] {
			t.Errorf("row %02d:\n got %s\nwant %s", r, sb.String(), want[r])
		}
	}
}

func TestEncodeLengthLimit(t *testing.T) {
	for _, n := range []int{0, 1, 180} {
		mods, err := Encode(strings.Repeat("a", n))
		if err != nil {
			t.Fatalf("Encode(%d bytes): unexpected error: %v", n, err)
		}
		if len(mods) != 53 || len(mods[0]) != 53 {
			t.Fatalf("Encode(%d bytes): size = %dx%d, want 53x53", n, len(mods), len(mods[0]))
		}
	}
	if _, err := Encode(strings.Repeat("a", 181)); err == nil {
		t.Fatal("Encode(181 bytes): expected error, got nil")
	}
}

func TestFunctionPatterns(t *testing.T) {
	mods, err := Encode("hello")
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}

	// Timing patterns.
	for i := 8; i < 45; i++ {
		want := i%2 == 0
		if mods[6][i] != want || mods[i][6] != want {
			t.Fatalf("timing mismatch at %d", i)
		}
	}
	// Dark module at (4*9+9, 8).
	if !mods[45][8] {
		t.Fatal("dark module (45,8) is light")
	}
	// Both version 9 information blocks (0x09a99).
	for i := range 18 {
		want := (version9Info>>i)&1 != 0
		a, b := 42+i%3, i/3
		if mods[a][b] != want || mods[b][a] != want {
			t.Fatalf("version info bit %d mismatch", i)
		}
	}
}

func TestTerminalGeometry(t *testing.T) {
	if got := Terminal(nil); got != "" {
		t.Fatalf("Terminal(nil) = %q, want empty", got)
	}

	mods, err := Encode("hello")
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	term := Terminal(mods)
	if !strings.HasSuffix(term, "\n") {
		t.Fatal("Terminal output does not end with newline")
	}

	lines := strings.Split(strings.TrimSuffix(term, "\n"), "\n")
	if len(lines) != 31 { // (53 + 8 + 1) / 2
		t.Fatalf("line count = %d, want 31", len(lines))
	}

	const prefix, suffix = blackOnWhite, "\x1b[0m"
	for i, line := range lines {
		if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, suffix) {
			t.Fatalf("line %d missing ANSI colour/reset", i)
		}
		body := line[len(prefix) : len(line)-len(suffix)]
		if got := utf8.RuneCountInString(body); got != 61 { // 53 + 8
			t.Fatalf("line %d width = %d runes, want 61", i, got)
		}
		runes := []rune(body)
		// Top 4 rows (lines 0..1) and bottom 4 rows (lines 29..30) must be quiet zone.
		if i < 2 || i >= 29 {
			for c, ch := range runes {
				if ch != ' ' {
					t.Fatalf("line %d col %d in vertical quiet zone = %q, want space", i, c, ch)
				}
			}
		}
		// Left 4 and right 4 columns must be quiet zone on every line.
		for c := range 4 {
			if runes[c] != ' ' || runes[len(runes)-1-c] != ' ' {
				t.Fatalf("line %d horizontal quiet zone not light at offset %d", i, c)
			}
		}
	}
}
