package hostfiles

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStagedNameKeepsExtensionWithin255Bytes(t *testing.T) {
	if got := StagedName("abc", "a.png"); got != "abc-a.png" {
		t.Fatalf("short name %q", got)
	}
	long := strings.Repeat("λ", 200) + ".tar.gz"
	got := StagedName("0123456789abcdef0123456789abcdef", long)
	if len(got) > 255 || !strings.HasSuffix(got, ".gz") || !strings.HasPrefix(got, "0123456789abcdef0123456789abcdef-λ") || !utf8.ValidString(got) {
		t.Fatalf("long name %q (%d bytes)", got, len(got))
	}
}
