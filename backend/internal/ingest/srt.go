package ingest

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type SubtitleCue struct {
	StartMS int64
	EndMS   int64
	Text    string
}

// ParseSRT reads blank-line-delimited cues in file order.
func ParseSRT(reader io.Reader) ([]SubtitleCue, error) {
	scanner := bufio.NewScanner(reader)
	var cues []SubtitleCue
	var block []string
	for {
		readLine := scanner.Scan()
		if readLine && strings.TrimSpace(scanner.Text()) != "" {
			block = append(block, scanner.Text())
			continue
		}
		if err := scanner.Err(); err != nil {
			if errors.Is(err, bufio.ErrTooLong) {
				return nil, ErrInvalidMedia
			}
			return nil, err
		}
		if len(block) > 0 {
			cue, err := parseSRTBlock(block)
			if err != nil {
				return nil, fmt.Errorf("%w: SRT block %d", err, len(cues)+1)
			}
			cues = append(cues, cue)
			block = block[:0]
		}
		if !readLine {
			break
		}
	}
	if len(cues) == 0 {
		return nil, ErrInvalidMedia
	}
	return cues, nil
}

func parseSRTBlock(lines []string) (SubtitleCue, error) {
	first := strings.TrimPrefix(strings.TrimSpace(lines[0]), "\uFEFF")
	if _, err := strconv.ParseUint(strings.TrimSpace(first), 10, 64); err == nil {
		lines = lines[1:]
		if len(lines) > 0 {
			first = lines[0]
		}
	}
	if len(lines) < 2 {
		return SubtitleCue{}, ErrInvalidMedia
	}
	cue, matched, err := readCueTiming(first, ",")
	if err != nil || !matched {
		return SubtitleCue{}, ErrInvalidMedia
	}
	cue.Text = strings.Join(lines[1:], "\n")
	return cue, nil
}
