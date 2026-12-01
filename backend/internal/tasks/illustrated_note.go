package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"videoassistant/backend/internal/frames"
	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/transcript"
)

const (
	StageIllustratedNote = "illustrated_note"
	NoteGenerator        = "illustrated-note/v1"
)

var errNoteEvidenceChanged = errors.New("illustrated note source evidence is incomplete or changed")

type NoteDocument struct {
	ID        string        `json:"id"`
	VersionID string        `json:"version_id"`
	Revision  int           `json:"revision"`
	Generator string        `json:"generator"`
	Title     string        `json:"title"`
	Chapters  []NoteChapter `json:"chapters"`
}

type NoteChapter struct {
	ID           string      `json:"id"`
	Title        string      `json:"title"`
	StartMS      int64       `json:"start_ms"`
	EndMS        int64       `json:"end_ms"`
	Blocks       []NoteBlock `json:"blocks"`
	VisualReason string      `json:"visual_reason,omitempty"`
}

type NoteBlock struct {
	ID       string       `json:"id"`
	Kind     string       `json:"kind"`
	Text     string       `json:"text,omitempty"`
	Evidence NoteEvidence `json:"evidence"`
}

type NoteEvidence struct {
	ID          string `json:"id"`
	Modality    string `json:"modality"`
	StartMS     *int64 `json:"start_ms,omitempty"`
	EndMS       *int64 `json:"end_ms,omitempty"`
	TimestampUS *int64 `json:"timestamp_us,omitempty"`
}

func scheduleIllustratedNote(tx *gorm.DB, owner, version string) error {
	var exists bool
	if err := tx.Raw("SELECT EXISTS (SELECT 1 FROM processing_tasks WHERE version_id = ? AND stage = ?)",
		version, StageIllustratedNote).Row().Scan(&exists); err != nil || exists {
		return err
	}
	return enqueueStage(tx, owner, version, StageIllustratedNote, idempotency.Digest([]byte(NoteGenerator)))
}

func finishIllustratedNote(ctx context.Context, tx *gorm.DB, task taskRow, now time.Time, outcome Outcome) error {
	if outcome.ErrorCode != "" {
		return finishFailed(tx, task, now, outcome)
	}
	document, err := assembleNote(ctx, tx, task)
	if errors.Is(err, errNoteEvidenceChanged) || errors.Is(err, sql.ErrNoRows) {
		return finishFailed(tx, task, now, Outcome{ErrorCode: "NOTE_EVIDENCE_UNAVAILABLE"})
	}
	if err != nil {
		return err
	}
	if err := tx.Exec("INSERT INTO video_illustrated_notes (id, version_id, document) VALUES (?, ?, ?)",
		document.ID, document.VersionID, string(marshalJSON(document))).Error; err != nil {
		return err
	}
	return finishSucceeded(tx, task, now)
}

func assembleNote(ctx context.Context, tx *gorm.DB, task taskRow) (NoteDocument, error) {
	version := task.VersionID
	var title string
	var selectedBytes []byte
	err := tx.Raw(`SELECT v.title, s.items FROM video_chapter_selections s
		JOIN video_versions vv ON vv.id = s.version_id
		JOIN videos v ON v.id = vv.video_id
		WHERE s.version_id = ? AND v.owner_id = ? AND v.deleted_at IS NULL`, version, task.OwnerID).Row().Scan(&title, &selectedBytes)
	if err != nil {
		return NoteDocument{}, err
	}
	var selected []frames.ChapterSelection
	if err := json.Unmarshal(selectedBytes, &selected); err != nil {
		return NoteDocument{}, err
	}
	chapters, err := readChapterItems(tx, version)
	if err != nil {
		return NoteDocument{}, err
	}
	var segmentIDs, frameIDs []string
	for _, chapter := range chapters {
		for _, point := range chapter.KeyPoints {
			segmentIDs = append(segmentIDs, point.SegmentID)
		}
	}
	for _, item := range selected {
		if item.Frame != nil {
			frameIDs = append(frameIDs, item.Frame.ID)
		}
	}
	if len(segmentIDs) == 0 || len(frameIDs) == 0 {
		return NoteDocument{}, errNoteEvidenceChanged
	}
	var segments []transcript.Segment
	if err := tx.WithContext(ctx).Table("segments").Select("id, content AS text, start_ms, end_ms").
		Where("version_id = ? AND modality = ? AND id IN ?", version, transcript.Modality, segmentIDs).Find(&segments).Error; err != nil {
		return NoteDocument{}, err
	}
	var images []frames.Frame
	if err := tx.Table("video_frames").Where("version_id = ? AND id IN ?", version, frameIDs).Find(&images).Error; err != nil {
		return NoteDocument{}, err
	}
	return buildNote(version, title, chapters, selected, segments, images)
}

func buildNote(version, title string, chapters []Chapter, selected []frames.ChapterSelection,
	segments []transcript.Segment, images []frames.Frame) (NoteDocument, error) {
	if len(chapters) == 0 || len(chapters) != len(selected) || len(images) == 0 {
		return NoteDocument{}, errNoteEvidenceChanged
	}
	cues := make(map[string]transcript.Segment, len(segments))
	for _, segment := range segments {
		cues[segment.ID] = segment
	}
	framesByID := make(map[string]frames.Frame, len(images))
	for _, image := range images {
		framesByID[image.ID] = image
	}
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(NoteGenerator+"/"+version))
	note := NoteDocument{ID: id.String(), VersionID: version, Title: title, Revision: 1, Generator: NoteGenerator,
		Chapters: make([]NoteChapter, 0, len(chapters))}
	for i, source := range chapters {
		pick := selected[i]
		hasFrame := pick.Frame != nil
		if pick.ChapterID != source.ID || len(source.KeyPoints) == 0 || hasFrame == (pick.Reason != "") {
			return NoteDocument{}, errNoteEvidenceChanged
		}
		chapter := NoteChapter{ID: source.ID, Title: source.Title, StartMS: source.StartMS, EndMS: source.EndMS,
			VisualReason: selected[i].Reason}
		for _, point := range source.KeyPoints {
			cue, ok := cues[point.SegmentID]
			text := excerpt(strings.Join(strings.Fields(cue.Text), " "), 160)
			if !ok || text == "" || cue.StartMS < source.StartMS || cue.EndMS > source.EndMS || cue.EndMS <= cue.StartMS {
				return NoteDocument{}, errNoteEvidenceChanged
			}
			chapter.Blocks = append(chapter.Blocks, NoteBlock{ID: uuid.NewSHA1(id, []byte(source.ID+"/transcript/"+cue.ID)).String(),
				Kind: "excerpt", Text: text, Evidence: NoteEvidence{ID: cue.ID, Modality: "transcript", StartMS: &cue.StartMS, EndMS: &cue.EndMS}})
		}
		if image := selected[i].Frame; image != nil {
			bound, ok := framesByID[image.ID]
			if !ok || bound != *image || bound.VersionID != version || bound.TimestampUS < 0 ||
				bound.TimestampUS/1000 < source.StartMS || bound.TimestampUS/1000 >= source.EndMS {
				return NoteDocument{}, errNoteEvidenceChanged
			}
			chapter.Blocks = append(chapter.Blocks, NoteBlock{ID: uuid.NewSHA1(id, []byte(source.ID+"/frame/"+bound.ID)).String(),
				Kind: "image", Evidence: NoteEvidence{ID: bound.ID, Modality: "frame", TimestampUS: &bound.TimestampUS}})
		}
		note.Chapters = append(note.Chapters, chapter)
	}
	return note, nil
}
