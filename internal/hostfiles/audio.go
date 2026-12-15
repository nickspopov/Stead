package hostfiles

import (
	"encoding/binary"
	"errors"
)

type WAVFormat struct {
	Channels, SampleRate int
	Seconds              float64
}

// ParseWAV uses the same PCM constraints at admission and when budgeting history.
func ParseWAV(data []byte) (WAVFormat, error) {
	invalid := errors.New("expected a 16-bit PCM WAV file (mono or stereo, 8-96 kHz)")
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return WAVFormat{}, invalid
	}
	le := binary.LittleEndian
	var format WAVFormat
	for at := 12; at+8 <= len(data); {
		tag := string(data[at : at+4])
		size := int64(le.Uint32(data[at+4 : at+8]))
		body := data[at+8:]
		// Streaming encoders use the all-ones sentinel when size is unknown.
		if tag == "data" && size == 0xffffffff {
			size = int64(len(body))
		}
		if size > int64(len(body)) {
			return WAVFormat{}, invalid
		}
		switch tag {
		case "fmt ":
			if size < 16 || format.Channels != 0 || le.Uint16(body) != 1 || le.Uint16(body[14:]) != 16 {
				return WAVFormat{}, invalid
			}
			format.Channels = int(le.Uint16(body[2:]))
			format.SampleRate = int(le.Uint32(body[4:]))
			if format.Channels < 1 || format.Channels > 2 || format.SampleRate < 8000 || format.SampleRate > 96000 || int(le.Uint16(body[12:])) != 2*format.Channels || int(le.Uint32(body[8:])) != 2*format.Channels*format.SampleRate {
				return WAVFormat{}, invalid
			}
		case "data":
			if format.Channels == 0 || size == 0 || size%int64(2*format.Channels) != 0 || format.Seconds != 0 {
				return WAVFormat{}, invalid
			}
			format.Seconds = float64(size) / float64(2*format.Channels*format.SampleRate)
		}
		at += 8 + int(size) + int(size&1)
	}
	if format.Seconds == 0 {
		return WAVFormat{}, invalid
	}
	return format, nil
}
