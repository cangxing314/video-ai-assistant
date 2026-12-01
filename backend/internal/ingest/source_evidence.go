package ingest

import (
	"context"
	"crypto/sha256"
	"fmt"

	"gorm.io/gorm"

	"videoassistant/backend/internal/transcript"
)

const EvidenceFrame = "frame"

type SourceEvidence struct {
	VideoID     string  `json:"video_id"`
	VersionID   string  `json:"version_id"`
	EvidenceID  string  `json:"evidence_id"`
	Kind        string  `json:"kind"`
	VideoTitle  string  `json:"video_title"`
	SHA256      string  `json:"sha256"`
	StartMS     *int64  `json:"start_ms,omitempty"`
	EndMS       *int64  `json:"end_ms,omitempty"`
	Text        *string `json:"text,omitempty"`
	TimestampUS *int64  `json:"timestamp_us,omitempty"`
	Width       int     `json:"width,omitempty"`
	Height      int     `json:"height,omitempty"`
	ImageURL    string  `json:"image_url,omitempty"`
}

func (s *Service) GetSourceEvidence(ctx context.Context, owner, video, version, kind, evidenceID string) (SourceEvidence, error) {
	result := SourceEvidence{VideoID: video, VersionID: version, EvidenceID: evidenceID, Kind: kind}
	// 所有归属和当前版本条件与证据读取放在同一个查询中。
	query := ownedCurrentVersion(s.repo.db.WithContext(ctx), owner, video).Where("vv.id = ?", version)
	switch kind {
	case transcript.Modality:
		var cue struct {
			Title, Text    string
			StartMS, EndMS int64
		}
		err := query.Select("v.title, s.content AS text, s.start_ms, s.end_ms").
			Joins("JOIN segments AS s ON s.version_id = vv.id").
			Where("s.id = ? AND s.modality = ?", evidenceID, transcript.Modality).Take(&cue).Error
		if err != nil {
			return SourceEvidence{}, found(err)
		}
		result.VideoTitle = cue.Title
		result.StartMS, result.EndMS, result.Text = &cue.StartMS, &cue.EndMS, &cue.Text
		result.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(cue.Text)))
	case EvidenceFrame:
		var frame struct {
			Title, SHA256 string
			TimestampUS   int64
			Width, Height int
		}
		err := query.Select("v.title, f.sha256, f.timestamp_us, f.width, f.height").
			Joins("JOIN video_frames AS f ON f.version_id = vv.id").
			Where("f.id = ?", evidenceID).Take(&frame).Error
		if err != nil {
			return SourceEvidence{}, found(err)
		}
		result.VideoTitle, result.SHA256 = frame.Title, frame.SHA256
		result.TimestampUS, result.Width, result.Height = &frame.TimestampUS, frame.Width, frame.Height
		result.ImageURL = "/api/v1/videos/" + video + "/frames/" + evidenceID + "/image"
	default:
		return SourceEvidence{}, InvalidInput("kind must be transcript or frame")
	}
	return result, nil
}

func ownedCurrentVersion(db *gorm.DB, owner, video string) *gorm.DB {
	return db.Table("videos AS v").
		Joins("JOIN "+visibleVersionJoin).
		Joins("JOIN users AS u ON u.id = v.owner_id AND u.status = 'active'").
		Where("v.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL", video, owner)
}
