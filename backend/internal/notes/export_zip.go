package notes

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const maxExportBytes = 256 << 20

var ErrExportTooLarge = errors.New("the export exceeds 256 MiB")

type ExportFrame struct {
	NoteID, RunID, VideoID, FrameID string
}

type OpenExportFrame func(context.Context, ExportFrame) (io.ReadCloser, string, error)

type exportAsset struct {
	FrameID string `json:"frame_id"`
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
}

type exportItem struct {
	VideoID   string        `json:"video_id"`
	Position  uint64        `json:"position,omitempty"`
	VersionID *string       `json:"version_id"`
	NoteID    string        `json:"note_id,omitempty"`
	Revision  uint64        `json:"note_revision,omitempty"`
	Markdown  string        `json:"markdown,omitempty"`
	Images    []exportAsset `json:"images,omitempty"`
}

type exportWriter struct {
	ctx       context.Context
	zip       *zip.Writer
	origin    string
	open      OpenExportFrame
	remaining int64
}

func WriteExport(ctx context.Context, output io.Writer, origin string, snapshot ExportSnapshot, open OpenExportFrame) error {
	w := exportWriter{ctx: ctx, zip: zip.NewWriter(output), origin: origin, open: open, remaining: maxExportBytes}
	manifest := struct {
		CollectionID string       `json:"collection_id,omitempty"`
		Revision     uint64       `json:"collection_revision,omitempty"`
		Items        []exportItem `json:"items"`
	}{Items: make([]exportItem, 0, len(snapshot.Notes))}
	if overview := snapshot.Collection; overview != nil {
		manifest.CollectionID, manifest.Revision = overview.ID, overview.Revision
		var index strings.Builder
		fmt.Fprintf(&index, "# %s\n\n", markdownText(overview.Title))
		byVideo := make(map[string]Note, len(snapshot.Notes))
		for _, note := range snapshot.Notes {
			byVideo[note.VideoID] = note
		}
		for _, member := range overview.Items {
			item := exportItem{VideoID: member.VideoID, Position: member.Position, VersionID: member.VersionID}
			title := markdownText(member.Title)
			if note, ok := byVideo[member.VideoID]; ok {
				prefix := fmt.Sprintf("%03d-%s/", member.Position, member.VideoID)
				var err error
				item, err = w.writeNote(note, prefix, member.Position)
				if err != nil {
					return err
				}
				fmt.Fprintf(&index, "## [%s](%s)\n\n", title, item.Markdown)
			} else {
				fmt.Fprintf(&index, "## %s\n\n图文笔记尚未就绪。\n\n", title)
			}
			for _, chapter := range member.Chapters {
				if len(chapter.KeyPoints) == 0 {
					continue
				}
				fmt.Fprintf(&index, "- [%s](%s)\n", markdownText(chapter.Title),
					w.playback(member.VideoID, *member.VersionID, chapter.StartMS))
				for _, point := range chapter.KeyPoints {
					fmt.Fprintf(&index, "  - %s\n", markdownText(point.Text))
				}
			}
			index.WriteByte('\n')
			manifest.Items = append(manifest.Items, item)
		}
		if err := w.write("README.md", strings.NewReader(index.String())); err != nil {
			return err
		}
	} else {
		note, err := w.writeNote(snapshot.Notes[0], "", 0)
		if err != nil {
			return err
		}
		manifest.Items = append(manifest.Items, note)
	}
	body, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	if err := w.write("manifest.json", strings.NewReader(string(body))); err != nil {
		return err
	}
	return w.zip.Close()
}

// Match the stable inline links emitted by the editor. A link must also be present in the note's evidence set.
var evidenceLink = regexp.MustCompile(`(!?)\[([^\]\r\n]*)\]\((/api/v1/notes/[a-f0-9-]+/(?:evidence/(?:transcript|frame)/[a-f0-9-]+|frames/[a-f0-9-]+/image))\)`)

func (w *exportWriter) writeNote(note Note, prefix string, position uint64) (exportItem, error) {
	item := exportItem{VideoID: note.VideoID, Position: position, VersionID: &note.VersionID, NoteID: note.ID,
		Revision: note.Revision, Markdown: prefix + "note.md"}
	images := make(map[string]exportAsset)
	addImage := func(frame ExportFrame) (string, error) {
		relative := "assets/" + frame.FrameID + ".jpg"
		if _, ok := images[frame.FrameID]; !ok {
			file, digest, err := w.open(w.ctx, frame)
			if err != nil {
				return "", err
			}
			err = w.write(prefix+relative, file)
			closeErr := file.Close()
			if err = errors.Join(err, closeErr); err != nil {
				return "", err
			}
			asset := exportAsset{FrameID: frame.FrameID, Path: prefix + relative, SHA256: digest}
			images[frame.FrameID] = asset
			item.Images = append(item.Images, asset)
		}
		return relative, nil
	}
	var body strings.Builder
	fmt.Fprintf(&body, "# %s\n\n", markdownText(note.Title))
	evidence := make(map[string]int64)
	base := "/api/v1/notes/" + note.ID
	for _, source := range note.Evidence {
		if source.StartMS != nil {
			evidence[base+"/evidence/transcript/"+source.ID] = *source.StartMS
		}
		if source.TimestampUS != nil {
			evidence[base+"/frames/"+source.ID+"/image"] = *source.TimestampUS / 1000
			evidence[base+"/evidence/frame/"+source.ID] = *source.TimestampUS / 1000
		}
	}
	var renderErr error
	body.WriteString(evidenceLink.ReplaceAllStringFunc(chapterMarker.ReplaceAllString(note.BodyMarkdown, ""), func(link string) string {
		parts := evidenceLink.FindStringSubmatch(link)
		destination := parts[3]
		ms, found := evidence[destination]
		if !found || renderErr != nil {
			return link
		}
		play := w.playback(note.VideoID, note.VersionID, ms)
		segments := strings.Split(destination, "/")
		frame := segments[len(segments)-1]
		if frame == "image" {
			frame = segments[len(segments)-2]
		}
		if segments[len(segments)-2] == "transcript" {
			return "[" + parts[2] + "](" + play + ")"
		}
		var image string
		image, renderErr = addImage(ExportFrame{NoteID: note.ID, FrameID: frame})
		if parts[1] == "!" {
			return "![" + parts[2] + "](" + image + ")"
		}
		return "[" + parts[2] + "](" + play + ")\n\n![" + parts[2] + "](" + image + ")"
	}))
	if renderErr != nil {
		return item, renderErr
	}
	for _, attachment := range note.Answers {
		if err := w.writeAnswer(&body, attachment, addImage); err != nil {
			return item, err
		}
	}
	return item, w.write(item.Markdown, strings.NewReader(body.String()))
}

func (w *exportWriter) writeAnswer(body *strings.Builder, attachment AnswerAttachment, addImage func(ExportFrame) (string, error)) error {
	fmt.Fprintf(body, "\n\n## 问答 · %s\n\n%s\n", markdownText(attachment.Question), markdownText(attachment.Answer.Answer.Message))
	for _, source := range attachment.Answer.Evidence {
		if source.StartMS != nil {
			fmt.Fprintf(body, "\n- [视频依据 · %s %s](%s) · %s", markdownText(source.VideoTitle),
				labelTime(*source.StartMS), w.playback(source.VideoID, source.VersionID, *source.StartMS), markdownText(source.Text))
		}
	}
	if report := attachment.Answer.Collaboration; report != nil {
		for _, frame := range report.Frames {
			ms := frame.TimestampUS / 1000
			image, err := addImage(ExportFrame{RunID: attachment.RunID, VideoID: frame.VideoID, FrameID: frame.FrameID})
			if err != nil {
				return err
			}
			fmt.Fprintf(body, "\n- [画面依据 · %s %s](%s) · %s\n\n![画面依据](%s)\n", markdownText(frame.VideoTitle),
				labelTime(ms), w.playback(frame.VideoID, frame.VersionID, ms), markdownText(frame.Text), image)
		}
	}
	if additions := attachment.Answer.Additions; additions != nil {
		if additions.Supplement != "" {
			fmt.Fprintf(body, "\n\n### 模型补充\n\n%s\n", markdownText(additions.Supplement))
		}
		for _, source := range additions.WebSources {
			link, err := url.Parse(source.URL)
			if err == nil && (link.Scheme == "http" || link.Scheme == "https") && link.Hostname() != "" && link.User == nil {
				fmt.Fprintf(body, "\n- [网页依据 · %s](<%s>) · %s", markdownText(source.Title),
					strings.ReplaceAll(link.String(), ">", "%3E"), markdownText(source.Excerpt))
			}
		}
	}
	body.WriteByte('\n')
	return nil
}

func markdownText(value string) string { return escapeMarkdown(oneLine(value)) }

func (w *exportWriter) playback(video, version string, ms int64) string {
	query := url.Values{"video": {video}, "version": {version}, "t": {strconv.FormatInt(ms, 10)}}
	return w.origin + "/?" + query.Encode()
}

func (w *exportWriter) write(path string, source io.Reader) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	file, err := w.zip.Create(path)
	if err != nil {
		return err
	}
	n, err := io.Copy(file, io.LimitReader(source, w.remaining+1))
	w.remaining -= n
	if w.remaining < 0 {
		return ErrExportTooLarge
	}
	return err
}
