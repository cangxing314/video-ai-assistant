package asr

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
)

const wavHeaderSize = 44
const pcmBytesPerMS = 32

var errInvalidWAV = errors.New("expected a 16 kHz mono 16-bit PCM WAV with audio samples")

type wavLayout struct {
	fileSize, pcmOffset, pcmSize int64
}

func readWAVLayout(ctx context.Context, audio io.ReadSeeker) (wavLayout, error) {
	size, err := audio.Seek(0, io.SeekEnd)
	if err != nil {
		return wavLayout{}, err
	}
	if _, err := audio.Seek(0, io.SeekStart); err != nil {
		return wavLayout{}, err
	}
	var header [12]byte
	if _, err := io.ReadFull(audio, header[:]); err != nil || string(header[:4]) != "RIFF" ||
		string(header[8:12]) != "WAVE" || int64(binary.LittleEndian.Uint32(header[4:8])) != size-8 {
		return wavLayout{}, errInvalidWAV
	}
	layout := wavLayout{fileSize: size}
	hasFormat := false
	for offset := int64(len(header)); offset < size; {
		if err := ctx.Err(); err != nil {
			return wavLayout{}, err
		}
		if _, err := audio.Seek(offset, io.SeekStart); err != nil {
			return wavLayout{}, err
		}
		var chunk [8]byte
		if _, err := io.ReadFull(audio, chunk[:]); err != nil {
			return wavLayout{}, errInvalidWAV
		}
		chunkSize := int64(binary.LittleEndian.Uint32(chunk[4:8]))
		start := offset + int64(len(chunk))
		next := start + chunkSize + chunkSize%2
		if next > size {
			return wavLayout{}, errInvalidWAV
		}
		switch string(chunk[:4]) {
		case "fmt ":
			if hasFormat || chunkSize < 16 || !readPCMFormat(audio) {
				return wavLayout{}, errInvalidWAV
			}
			hasFormat = true
		case "data":
			if layout.pcmSize != 0 || chunkSize == 0 || chunkSize%2 != 0 {
				return wavLayout{}, errInvalidWAV
			}
			layout.pcmOffset, layout.pcmSize = start, chunkSize
		}
		offset = next
	}
	if !hasFormat || layout.pcmSize == 0 {
		return wavLayout{}, errInvalidWAV
	}
	return layout, nil
}

func readPCMFormat(audio io.Reader) bool {
	var format [16]byte
	_, err := io.ReadFull(audio, format[:])
	return err == nil && binary.LittleEndian.Uint16(format[0:2]) == 1 &&
		binary.LittleEndian.Uint16(format[2:4]) == 1 && binary.LittleEndian.Uint32(format[4:8]) == 16000 &&
		binary.LittleEndian.Uint32(format[8:12]) == 32000 && binary.LittleEndian.Uint16(format[12:14]) == 2 &&
		binary.LittleEndian.Uint16(format[14:16]) == 16
}

func writePCMHeader(wav []byte, pcmSize int) {
	copy(wav[:4], "RIFF")
	binary.LittleEndian.PutUint32(wav[4:8], uint32(pcmSize+wavHeaderSize-8))
	copy(wav[8:16], "WAVEfmt ")
	binary.LittleEndian.PutUint32(wav[16:20], 16)
	binary.LittleEndian.PutUint16(wav[20:22], 1)
	binary.LittleEndian.PutUint16(wav[22:24], 1)
	binary.LittleEndian.PutUint32(wav[24:28], 16000)
	binary.LittleEndian.PutUint32(wav[28:32], 32000)
	binary.LittleEndian.PutUint16(wav[32:34], 2)
	binary.LittleEndian.PutUint16(wav[34:36], 16)
	copy(wav[36:40], "data")
	binary.LittleEndian.PutUint32(wav[40:44], uint32(pcmSize))
}

func isSilentPCM(samples []byte) bool {
	for _, value := range samples {
		if value != 0 {
			return false
		}
	}
	return true
}
