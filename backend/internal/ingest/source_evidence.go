package ingest

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"

	"gorm.io/gorm"

	"videoassistant/backend/internal/conversations"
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
	query := ownedCurrentVersion(s.repo.db.WithContext(ctx), owner, video).Where("vv.id = ?", version)
	result, err := readSourceEvidence(query, kind, evidenceID)
	if err == nil && kind == EvidenceFrame {
		result.ImageURL = "/api/v1/videos/" + video + "/frames/" + evidenceID + "/image"
	}
	return result, err
}

func (s *Service) GetConversationEvidence(ctx context.Context, owner, conversation, kind, evidenceID string) (SourceEvidence, error) {
	query := conversations.OwnedVideoVersion(s.repo.db.WithContext(ctx), owner, conversation)
	result, err := readSourceEvidence(query, kind, evidenceID)
	if err == nil && kind == EvidenceFrame {
		result.ImageURL = "/api/v1/conversations/" + conversation + "/frames/" + evidenceID + "/image"
	}
	return result, err
}

func (s *Service) OpenConversationFrame(ctx context.Context, owner, conversation, frame string) (*os.File, string, error) {
	query := conversations.OwnedVideoVersion(s.repo.db.WithContext(ctx), owner, conversation)
	return s.openFrameInVersion(query, frame)
}

func (s *Service) GetCollectionConversationEvidence(ctx context.Context, owner, conversation, video, kind, evidenceID string) (SourceEvidence, error) {
	query := conversations.OwnedCollectionVideoVersion(s.repo.db.WithContext(ctx), owner, conversation, video)
	result, err := readSourceEvidence(query, kind, evidenceID)
	if err == nil && kind == EvidenceFrame {
		result.ImageURL = "/api/v1/conversations/" + conversation + "/videos/" + video + "/frames/" + evidenceID + "/image"
	}
	return result, err
}

func (s *Service) OpenCollectionConversationFrame(ctx context.Context, owner, conversation, video, frame string) (*os.File, string, error) {
	query := conversations.OwnedCollectionVideoVersion(s.repo.db.WithContext(ctx), owner, conversation, video)
	return s.openFrameInVersion(query, frame)
}

func (s *Service) GetNoteEvidence(ctx context.Context, owner, note, kind, id string) (SourceEvidence, error) {
	result, err := readSourceEvidence(noteEvidenceVersion(s.repo.db.WithContext(ctx), owner, note, id), kind, id)
	if err == nil && kind == EvidenceFrame {
		result.ImageURL = "/api/v1/notes/" + note + "/frames/" + id + "/image"
	}
	return result, err
}

func (s *Service) OpenNoteFrame(ctx context.Context, owner, note, frame string) (*os.File, string, error) {
	return s.openFrameInVersion(noteEvidenceVersion(s.repo.db.WithContext(ctx), owner, note, frame), frame)
}

func noteEvidenceVersion(db *gorm.DB, owner, note, id string) *gorm.DB {
	return db.Table("video_illustrated_notes AS n").
		Joins("JOIN video_versions AS vv ON vv.id = n.version_id").
		Joins("JOIN videos AS v ON v.id = vv.video_id AND v.owner_id = ? AND v.deleted_at IS NULL", owner).
		Joins("JOIN users AS u ON u.id = v.owner_id AND u.status = 'active'").
		Where("n.id = ? AND JSON_SEARCH(n.document, 'one', ?, NULL, '$.chapters[*].blocks[*].evidence.id') IS NOT NULL", note, id)
}

func (s *Service) openFrameInVersion(query *gorm.DB, frame string) (*os.File, string, error) {
	record, err := readFrameInVersion(query, frame)
	if err != nil {
		return nil, "", err
	}
	return s.openFrameObject(record.SHA256)
}

func readSourceEvidence(query *gorm.DB, kind, evidenceID string) (SourceEvidence, error) {
	var result SourceEvidence
	const identity = "v.id AS video_id, vv.id AS version_id, v.title AS video_title, "
	// 授权范围和证据在同一条 SQL 中匹配，避免两个查询观察到不同的授权状态。
	switch kind {
	case transcript.Modality:
		err := query.Select(identity+"s.content AS text, s.start_ms, s.end_ms").
			Joins("JOIN segments AS s ON s.version_id = vv.id").
			Where("s.id = ? AND s.modality = ?", evidenceID, transcript.Modality).Take(&result).Error
		if err != nil {
			return SourceEvidence{}, found(err)
		}
		result.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(*result.Text)))
	case EvidenceFrame:
		err := query.Select(identity+"f.sha256, f.timestamp_us, f.width, f.height").
			Joins("JOIN video_frames AS f ON f.version_id = vv.id").
			Where("f.id = ?", evidenceID).Take(&result).Error
		if err != nil {
			return SourceEvidence{}, found(err)
		}
	default:
		return SourceEvidence{}, InvalidInput("kind must be transcript or frame")
	}
	result.Kind, result.EvidenceID = kind, evidenceID
	return result, nil
}

func ownedCurrentVersion(db *gorm.DB, owner, video string) *gorm.DB {
	return db.Table("videos AS v").
		Joins("JOIN "+visibleVersionJoin).
		Joins("JOIN users AS u ON u.id = v.owner_id AND u.status = 'active'").
		Where("v.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL", video, owner)
}
