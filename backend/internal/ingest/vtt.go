package ingest

import (
	"bufio"
	"bytes"
	"html"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

var vttCueMarkup = regexp.MustCompile(`<(?:/?[a-zA-Z][^<>\r\n]*|[0-9:.]+)>`)

// ParseVTT reads the plain-text subtitles and their playback ranges.
func ParseVTT(reader io.Reader) ([]SubtitleCue, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Split(scanVTTLine)
	if !scanner.Scan() {
		if err := subtitleScanError(scanner); err != nil {
			return nil, err
		}
		return nil, ErrInvalidMedia
	}
	header := strings.TrimPrefix(scanner.Text(), "\uFEFF")
	if (!strings.HasPrefix(header, "WEBVTT ") && !strings.HasPrefix(header, "WEBVTT\t") && header != "WEBVTT") ||
		strings.Contains(header, "-->") || !utf8.ValidString(header) {
		return nil, ErrInvalidMedia
	}
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			break
		}
		if strings.Contains(line, "-->") || !utf8.ValidString(line) {
			return nil, ErrInvalidMedia
		}
	}

	var cues []SubtitleCue
	seenCue := false
	err := scanSubtitleBlocks(scanner, func(lines []string) error {
		first := strings.TrimRight(lines[0], " \t")
		if first == "NOTE" || strings.HasPrefix(first, "NOTE ") || strings.HasPrefix(first, "NOTE\t") {
			return nil
		}
		if !seenCue && (first == "STYLE" || first == "REGION") {
			return nil
		}
		cue, err := parseVTTCue(lines)
		if err != nil {
			return err
		}
		seenCue = true
		if cue.Text != "" {
			cues = append(cues, cue)
		}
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

func parseVTTCue(lines []string) (SubtitleCue, error) {
	if !strings.Contains(lines[0], "-->") {
		lines = lines[1:]
	}
	if len(lines) == 0 {
		return SubtitleCue{}, ErrInvalidMedia
	}
	cue, matched, err := readCueTiming(lines[0], ".")
	if !matched || err != nil {
		return SubtitleCue{}, ErrInvalidMedia
	}
	text := strings.Join(lines[1:], "\n")
	if strings.Contains(text, "-->") || !utf8.ValidString(text) {
		return SubtitleCue{}, ErrInvalidMedia
	}
	// 样式、说话人标记和逐字时间戳不进入检索正文，保留其包裹的文字。
	cue.Text = strings.TrimSpace(html.UnescapeString(vttCueMarkup.ReplaceAllString(text, "")))
	return cue, nil
}

func scanVTTLine(data []byte, atEOF bool) (int, []byte, error) {
	i := bytes.IndexAny(data, "\r\n")
	if i >= 0 {
		if data[i] == '\r' {
			if i+1 == len(data) && !atEOF {
				return 0, nil, nil
			}
			if i+1 < len(data) && data[i+1] == '\n' {
				return i + 2, data[:i], nil
			}
		}
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}
