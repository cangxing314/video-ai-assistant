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
	err := scanSubtitleBlocks(scanner, func(block []string) error {
		cue, err := parseSRTBlock(block)
		if err != nil {
			return fmt.Errorf("%w: SRT block %d", err, len(cues)+1)
		}
		cues = append(cues, cue)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(cues) == 0 {
		return nil, ErrInvalidMedia
	}
	return cues, nil
}

func scanSubtitleBlocks(scanner *bufio.Scanner, readBlock func([]string) error) error {
	var block []string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) != "" {
			block = append(block, line)
			continue
		}
		if len(block) > 0 {
			if err := readBlock(block); err != nil {
				return err
			}
			block = block[:0]
		}
	}
	if err := subtitleScanError(scanner); err != nil {
		return err
	}
	if len(block) > 0 {
		return readBlock(block)
	}
	return nil
}

func subtitleScanError(scanner *bufio.Scanner) error {
	err := scanner.Err()
	if errors.Is(err, bufio.ErrTooLong) {
		return ErrInvalidMedia
	}
	return err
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
