package ingest

import (
	"context"
	"database/sql"
	"os"

	"gorm.io/gorm"

	"videoassistant/backend/internal/conversations"
)

func (s *Service) GetRunEvidence(ctx context.Context, owner, run, video, kind, evidenceID string) (SourceEvidence, error) {
	var result SourceEvidence
	err := s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		query, err := conversations.RunMemberVersion(tx, owner, run, video)
		if err != nil {
			return err
		}
		result, err = readSourceEvidence(query, kind, evidenceID)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return SourceEvidence{}, err
	}
	if kind == EvidenceFrame {
		result.ImageURL = "/api/v1/runs/" + run + "/videos/" + video + "/frames/" + evidenceID + "/image"
	}
	return result, nil
}

func (s *Service) OpenRunFrame(ctx context.Context, owner, run, video, frame string) (*os.File, string, error) {
	var digest string
	err := s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		query, err := conversations.RunMemberVersion(tx, owner, run, video)
		if err != nil {
			return err
		}
		record, err := readFrameInVersion(query, frame)
		digest = record.SHA256
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, "", err
	}
	return s.openFrameObject(digest)
}
