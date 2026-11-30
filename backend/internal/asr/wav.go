package asr

import (
	"encoding/binary"
	"errors"
)

var errInvalidWAV = errors.New("expected a 16 kHz mono 16-bit PCM WAV with audio samples")

func wavSamples(wav []byte) ([]byte, error) {
	if len(wav) < 12 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" ||
		uint64(binary.LittleEndian.Uint32(wav[4:8])) != uint64(len(wav)-8) {
		return nil, errInvalidWAV
	}
	hasFormat := false
	var samples []byte
	for chunks := wav[12:]; len(chunks) > 0; {
		if len(chunks) < 8 {
			return nil, errInvalidWAV
		}
		size := uint64(binary.LittleEndian.Uint32(chunks[4:8]))
		paddedSize := size + size%2
		if paddedSize > uint64(len(chunks)-8) {
			return nil, errInvalidWAV
		}
		content := chunks[8 : 8+int(size)]
		switch string(chunks[:4]) {
		case "fmt ":
			if hasFormat || len(content) < 16 || binary.LittleEndian.Uint16(content[:2]) != 1 ||
				binary.LittleEndian.Uint16(content[2:4]) != 1 || binary.LittleEndian.Uint32(content[4:8]) != 16000 ||
				binary.LittleEndian.Uint32(content[8:12]) != 32000 || binary.LittleEndian.Uint16(content[12:14]) != 2 ||
				binary.LittleEndian.Uint16(content[14:16]) != 16 {
				return nil, errInvalidWAV
			}
			hasFormat = true
		case "data":
			if samples != nil || len(content) == 0 || len(content)%2 != 0 {
				return nil, errInvalidWAV
			}
			samples = content
		}
		chunks = chunks[8+int(paddedSize):]
	}
	if !hasFormat || samples == nil {
		return nil, errInvalidWAV
	}
	return samples, nil
}

func isSilentPCM(samples []byte) bool {
	for _, value := range samples {
		if value != 0 {
			return false
		}
	}
	return true
}
