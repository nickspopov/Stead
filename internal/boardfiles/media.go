package boardfiles

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
)

const (
	MaxPictureBytes    = 50 << 20
	MaxPlayedBytes     = 500 << 20 // video and audio
	MaxNewPictureBytes = 20 << 20
	MediaPieceBytes    = 4 << 20
)

// mediaTypes are the files a board can read as media, by extension. Whether a
// browser can show one is the browser's matter.
var mediaTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".avif": "image/avif", ".bmp": "image/bmp", ".heic": "image/heic", ".svg": "image/svg+xml",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm", ".ogv": "video/ogg", ".mkv": "video/x-matroska",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".wav": "audio/wav", ".flac": "audio/flac", ".ogg": "audio/ogg", ".opus": "audio/ogg",
}

func mediaType(name string) (string, error) {
	if kind := mediaTypes[strings.ToLower(path.Ext(name))]; kind != "" {
		return kind, nil
	}
	return "", &Error{NotMedia, "the file name does not end like that of a picture, video or audio file"}
}

// Media is one piece of a picture, video or audio file. A reader asks for the
// pieces one after the other, so nobody on the way holds more than one.
type Media struct {
	Type string `json:"type"`
	Size int64  `json:"size"` // of the file
	// Version stands for this state of the file; the next piece is asked for with it.
	Version string `json:"version"`
	Piece   []byte `json:"-"`
}

// ReadMedia returns the piece of the media file at path that starts at offset.
// Every piece after the first needs the version that came with the first.
func (f *Folder) ReadMedia(path string, offset int64, version string) (Media, error) {
	kind, err := mediaType(path)
	if err != nil {
		return Media{}, err
	}
	out := Media{Type: kind}
	err = f.at(path, false, func(dir *os.Root, name string) error {
		file, info, err := f.open(dir, name)
		if err != nil {
			return err
		}
		defer file.Close()
		out.Size, out.Version = info.Size(), mediaVersion(info)
		switch {
		case strings.HasPrefix(kind, "image/") && out.Size > MaxPictureBytes:
			return &Error{TooLarge, "a picture can have at most 50 MiB"}
		case out.Size > MaxPlayedBytes:
			return &Error{TooLarge, "a video or audio file can have at most 500 MiB"}
		case offset != 0 && version != out.Version:
			return errMediaChanged
		case offset < 0 || offset > out.Size:
			return &Error{Invalid, "the file has no such piece"}
		}
		out.Piece = make([]byte, min(out.Size-offset, MediaPieceBytes))
		if _, err = file.ReadAt(out.Piece, offset); err == io.EOF {
			return errMediaChanged // shorter than it was
		} else if err != nil {
			return err
		}
		if info, err = file.Stat(); err != nil {
			return err
		}
		if mediaVersion(info) != out.Version {
			return errMediaChanged
		}
		return f.holdsAt(dir, path)
	})
	if err != nil {
		return Media{}, boardError(err)
	}
	return out, nil
}

var errMediaChanged = &Error{Conflict, "the file changed while it was read; read it again"}

// mediaVersion is cheaper than a hash, which would read the whole file for every piece.
func mediaVersion(info fs.FileInfo) string {
	inode := uint64(0)
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		inode = uint64(stat.Ino)
	}
	return fmt.Sprintf("%d-%d-%d", inode, info.Size(), info.ModTime().UnixNano())
}

// CheckNewPicture reports whether CreatePicture takes a file of this name and size.
func CheckNewPicture(path string, size int64) error {
	kind, err := mediaType(path)
	if err != nil || !strings.HasPrefix(kind, "image/") {
		return &Error{NotMedia, "a board can add pictures only, with a name like shot.png"}
	}
	if size > MaxNewPictureBytes {
		return &Error{TooLarge, "a new picture can have at most 20 MiB"}
	}
	return nil
}

// CreatePicture is Create for the bytes of a picture.
func (f *Folder) CreatePicture(path string, data []byte, commit Commit) (Saved, error) {
	if err := CheckNewPicture(path, int64(len(data))); err != nil {
		return Saved{}, err
	}
	return Saved{Path: path}, f.create(path, data, commit)
}
