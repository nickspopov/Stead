package hostfiles

import (
	"fmt"
	"path/filepath"
	"time"
	"unicode/utf8"
)

// maxNameBytes is the file name limit of APFS and most file systems.
const maxNameBytes = 255

// StagedName is the file name of a staged copy, id + "-" + name, cut to 255
// bytes with the extension kept so Finder and the default app still match it.
func StagedName(id, name string) string {
	full := id + "-" + name
	if len(full) <= maxNameBytes {
		return full
	}
	ext := filepath.Ext(name)
	if len(ext) > 16 {
		ext = ""
	}
	stem := name[:len(name)-len(ext)]
	cut := maxNameBytes - len(id) - 1 - len(ext)
	for cut > 0 && !utf8.RuneStart(stem[cut]) {
		cut--
	}
	return id + "-" + stem[:cut] + ext
}

// QuarantineAttr marks a file as downloaded: Gatekeeper prompts before macOS
// opens or runs it.
const QuarantineAttr = "com.apple.quarantine"

// quarantineValue is the com.apple.quarantine value macOS writes for a
// download: LaunchServices asks before it opens or runs a quarantined file.
func quarantineValue(now time.Time) []byte {
	return []byte(fmt.Sprintf("0083;%08x;Stead;", now.Unix()))
}
