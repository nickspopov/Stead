package emoji

import "testing"

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"👍": "+1", "👍\uFE0F": "+1", "👍🏽": "+1::skin-tone-4", "❤": "heart", "❤️": "heart",
		"+1": "+1", "thumbsup": "thumbsup", ":+1:": "+1", ":thumbsup::skin-tone-2:": "thumbsup::skin-tone-2",
		"custom_name": "custom_name", "party-parrot": "party-parrot", "おつかれさま": "おつかれさま", ":ありがとう::skin-tone-3:": "ありがとう::skin-tone-3", "🏳️‍🌈": "rainbow-flag",
		"☝🏽": "point_up::skin-tone-4", "👩🏿\u200d💻": "female-technologist::skin-tone-6",
	} {
		if got, ok := Normalize(in); !ok || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "::", "☃\u20e0x", "thumbs up", ":+1", "🦄x", "x🦄", "1\uFE0F\u20E3x", "a\u200db", "♞", "Thumbsup", "PARTY", "a::skin-tone-", "a::skin-tone-22", "a::skin-tone-7", "\U000E0001", "🏽👍", "🚀🏽", "👍🏽🏽", "👩\u200d💻🏽", "🧑🏽\u200d🤝\u200d🧑", "👩🏽\u200d❤\uFE0F\u200d👨"} {
		if got, ok := Normalize(in); ok {
			t.Errorf("Normalize(%q) = %q, want rejected", in, got)
		}
	}
}

func TestGlyph(t *testing.T) {
	for in, want := range map[string]string{
		"+1": "👍", "thumbsup": "👍", "👍": "👍", "+1::skin-tone-4": "👍🏽", "heart": "❤️", "custom_name": "", "smile": "😄",
		"rocket::skin-tone-4": "", "female-technologist::skin-tone-2": "👩🏻\u200d💻",
	} {
		if got := Glyph(in); bare(got) != bare(want) {
			t.Errorf("Glyph(%q) = %q, want %q", in, got, want)
		}
	}
}
