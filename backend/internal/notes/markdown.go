package notes

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"videoassistant/backend/internal/tasks"
)

const maxMarkdown = 200000
const maxProse = 8000

var chapterMarker = regexp.MustCompile(`(?m)^<!-- note-chapter:([0-9a-f-]{36}) -->\n`)

type chapterRange struct{ start, end int }

func chapterRanges(markdown string, baseline tasks.NoteDocument) ([]chapterRange, error) {
	if !utf8.ValidString(markdown) || utf8.RuneCountInString(markdown) > maxMarkdown {
		return nil, ErrInvalidInput
	}
	matches := chapterMarker.FindAllStringSubmatchIndex(markdown, len(baseline.Chapters)+1)
	if len(matches) != len(baseline.Chapters) {
		return nil, ErrInvalidChapters
	}
	ranges := make([]chapterRange, len(matches))
	for i, marker := range matches {
		if markdown[marker[2]:marker[3]] != baseline.Chapters[i].ID {
			return nil, ErrInvalidChapters
		}
		end := len(markdown)
		if i+1 < len(matches) {
			end = matches[i+1][0]
		}
		ranges[i] = chapterRange{start: marker[1], end: end}
	}
	return ranges, nil
}

func selection(markdown string, start, end int) (chapterRange, bool) {
	length := utf8.RuneCountInString(markdown)
	if start < 0 || end < start || end > length {
		return chapterRange{}, false
	}
	at := func(offset int) int {
		for index := range markdown {
			if offset == 0 {
				return index
			}
			offset--
		}
		return len(markdown)
	}
	return chapterRange{at(start), at(end)}, true
}

func baselineMarkdown(baseline tasks.NoteDocument) string {
	var body strings.Builder
	for _, chapter := range baseline.Chapters {
		fmt.Fprintf(&body, "<!-- note-chapter:%s -->\n%s", chapter.ID, renderChapter(baseline.ID, chapter))
	}
	return body.String()
}

func renderChapter(note string, chapter tasks.NoteChapter) string {
	var body strings.Builder
	fmt.Fprintf(&body, "## %s\n\n", escapeMarkdown(oneLine(chapter.Title)))
	for _, block := range chapter.Blocks {
		switch block.Kind {
		case "excerpt":
			fmt.Fprintf(&body, "- [原字幕 %s–%s](/api/v1/notes/%s/evidence/transcript/%s) · %s\n",
				labelTime(*block.Evidence.StartMS), labelTime(*block.Evidence.EndMS), note,
				block.Evidence.ID, escapeMarkdown(oneLine(block.Text)))
		case "image":
			fmt.Fprintf(&body, "- [原帧 %s](/api/v1/notes/%s/frames/%s/image)\n",
				labelTime(*block.Evidence.TimestampUS/1000), note, block.Evidence.ID)
		}
	}
	body.WriteByte('\n')
	return body.String()
}

func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

func labelTime(ms int64) string {
	return fmt.Sprintf("%02d:%02d", ms/60000, ms/1000%60)
}

func escapeMarkdown(text string) string {
	var safe strings.Builder
	for _, r := range text {
		if strings.ContainsRune("\\`*_{}[]<>()#+-.!|>~", r) {
			safe.WriteByte('\\')
		}
		safe.WriteRune(r)
	}
	return safe.String()
}
