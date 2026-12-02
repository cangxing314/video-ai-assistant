package conversations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"

	"gorm.io/gorm"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/vision"
)

type FrameWindow struct {
	VideoID        string
	StartMS, EndMS *int64
	ExcludeFrameID string
}

func (w FrameWindow) Valid() bool {
	return (w.StartMS == nil && w.EndMS == nil) ||
		(w.StartMS != nil && w.EndMS != nil && *w.StartMS >= 0 && *w.EndMS >= *w.StartMS && *w.EndMS <= math.MaxInt64/1000)
}

// ReadAgentFrameObservations reuses finished, metered frame analyses in the current run scope.
func (r *Repository) ReadAgentFrameObservations(ctx context.Context, runID string, epoch uint64, window FrameWindow) ([]agentservice.FrameObservation, error) {
	if !window.Valid() {
		return nil, errors.New("invalid frame window")
	}
	observations := make([]agentservice.FrameObservation, 0)
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		owner, err := activeRunOwner(tx, runID, epoch)
		if err != nil {
			return err
		}
		_, snapshot, limits, err := readRunSnapshot(tx, owner, runID)
		if err != nil {
			return err
		}
		if snapshot.VisualEnabled != nil && !*snapshot.VisualEnabled {
			return ErrNotFound
		}
		manifest := snapshot.Manifest
		access, err := readManifestMemberAccess(tx, owner, manifest)
		if err != nil {
			return err
		}
		found := window.VideoID == ""
		remaining := limits.MemberLimit
		for _, member := range manifest.Members {
			title, ok := access[manifestKey(member)]
			if !ok || member.VersionID == nil || (window.VideoID != "" && member.VideoID != window.VideoID) {
				continue
			}
			found = true
			query := observationQuery(tx, owner, *member.VersionID)
			if member.FrameAnalyses != nil {
				query = query.Where("a.task_id IN ?", *member.FrameAnalyses)
			}
			if window.StartMS != nil {
				query = query.Where("f.timestamp_us BETWEEN ? AND ?", *window.StartMS*1000, *window.EndMS*1000)
			}
			if window.ExcludeFrameID != "" {
				query = query.Where("f.id <> ?", window.ExcludeFrameID)
			}
			var rows []observationRow
			err := query.Order("f.timestamp_us, f.id, a.kind, a.created_at DESC, a.task_id DESC").Limit(limits.HitsPerMember).Find(&rows).Error
			if err != nil {
				return err
			}
			for _, row := range rows {
				observation, err := row.observation(member.VideoID, title, *member.VersionID)
				if err != nil {
					return err
				}
				if strings.TrimSpace(observation.Text) != "" {
					observations = append(observations, observation)
				}
			}
			remaining--
			if remaining == 0 {
				break
			}
		}
		if !found {
			return ErrNotFound
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	return observations, nil
}

func verifyAgentCollaboration(tx *gorm.DB, owner string, manifest RetrievalManifest, access map[manifestMemberKey]string,
	result agentservice.TextFactResult,
) error {
	report := result.Collaboration
	if report.FollowUpRounds < 0 || report.FollowUpRounds > 1 || report.Roles == nil || report.Frames == nil || report.Conflicts == nil {
		return agentservice.ErrInvalidRunResult
	}
	members := make(map[string]RetrievalMember)
	for _, member := range manifest.Members {
		if _, ok := access[manifestKey(member)]; ok {
			members[member.VideoID] = member
		}
	}
	frames := make(map[string]agentservice.FrameCitation)
	transcripts := make(map[string]agentservice.TranscriptCitation)
	ids := make(map[string]bool)
	for _, cite := range result.Evidence {
		transcripts[cite.EvidenceID], ids[cite.EvidenceID] = cite, true
	}
	for _, frame := range report.Frames {
		member, ok := members[frame.VideoID]
		if !ok || member.VersionID == nil || *member.VersionID != frame.VersionID || frame.FrameID == "" ||
			frame.AnalysisID == "" || frame.EvidenceURL != "/api/v1/runs/"+result.RunID+"/videos/"+frame.VideoID+"/evidence/frame/"+frame.FrameID {
			return agentservice.ErrInvalidRunResult
		}
		if member.FrameAnalyses != nil && !slices.Contains(*member.FrameAnalyses, frame.AnalysisID) {
			return agentservice.ErrInvalidRunResult
		}
		if _, duplicate := frames[frame.AnalysisID]; duplicate {
			return agentservice.ErrInvalidRunResult
		}
		var row observationRow
		err := observationQuery(tx, owner, frame.VersionID).Where("a.task_id = ? AND f.id = ?", frame.AnalysisID, frame.FrameID).Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return agentservice.ErrInvalidRunResult
		}
		if err != nil {
			return err
		}
		record, err := row.observation(frame.VideoID, access[manifestKey(member)], frame.VersionID)
		if err != nil {
			return err
		}
		if record != frame.FrameObservation {
			return agentservice.ErrInvalidRunResult
		}
		frames[frame.AnalysisID], ids[frame.FrameID] = frame, true
	}
	for _, conflict := range report.Conflicts {
		subtitle, ok := transcripts[conflict.SubtitleEvidenceID]
		frame, present := frames[conflict.FrameAnalysisID]
		if !ok || !present || conflict.VideoID != subtitle.VideoID || conflict.VideoID != frame.VideoID ||
			conflict.VersionID != subtitle.VersionID || conflict.VersionID != frame.VersionID || frame.Uncertain || frame.Kind != "ocr" ||
			frame.TimestampUS/1000 < *subtitle.StartMS || frame.TimestampUS/1000 >= *subtitle.EndMS ||
			strings.TrimSpace(conflict.Topic) == "" || conflict.SubtitleValue == "" || conflict.VisualValue == "" ||
			conflict.SubtitleValue == conflict.VisualValue ||
			!observationContains(subtitle.Text, conflict.Topic, conflict.SubtitleValue) ||
			!observationContains(frame.Text, conflict.Topic, conflict.VisualValue) {
			return agentservice.ErrInvalidRunResult
		}
	}
	expected := map[string]string{"coordinate": "coordinator", "research": "research", "visual": "visual",
		"visual-follow-up": "visual", "organize": "organizer"}
	tasks := make(map[string]bool)
	for _, role := range report.Roles {
		if tasks[role.TaskID] || expected[role.TaskID] != role.Role || role.Role == "" ||
			(role.Status != "completed" && role.Status != "insufficient" && role.Status != "failed") {
			return agentservice.ErrInvalidRunResult
		}
		for _, dependency := range role.Dependencies {
			if !tasks[dependency] {
				return agentservice.ErrInvalidRunResult
			}
		}
		for _, id := range role.EvidenceIDs {
			if !ids[id] {
				return agentservice.ErrInvalidRunResult
			}
		}
		tasks[role.TaskID] = true
	}
	if result.GraphRevision == agentservice.EvalSingleRevision {
		if len(tasks) != 1 || !tasks["organize"] {
			return agentservice.ErrInvalidRunResult
		}
	} else if !tasks["coordinate"] || !tasks["research"] || !tasks["organize"] || tasks["visual-follow-up"] != (report.FollowUpRounds == 1) {
		return agentservice.ErrInvalidRunResult
	}
	return nil
}

func observationContains(text, topic, value string) bool {
	normalize := func(value string) string {
		return strings.ToLower(strings.Join(strings.Fields(value), ""))
	}
	text = normalize(text)
	return strings.Contains(text, normalize(topic)) && strings.Contains(text, normalize(value))
}

type observationRow struct {
	FrameID, AnalysisID, Kind string
	TimestampUS               int64
	Result                    []byte
}

func observationQuery(tx *gorm.DB, owner, version string) *gorm.DB {
	return tx.Table("video_frames AS f").
		Select("f.id AS frame_id, f.timestamp_us, a.task_id AS analysis_id, a.kind, a.result").
		Joins("JOIN video_frame_analyses AS a ON a.frame_id = f.id").
		Joins("JOIN processing_tasks AS t ON t.id = a.task_id AND t.version_id = f.version_id AND t.owner_id = ?", owner).
		Where("f.version_id = ? AND t.stage = 'frame_analysis' AND t.status = 'succeeded' AND a.result IS NOT NULL", version)
}

func (row observationRow) observation(video, title, version string) (agentservice.FrameObservation, error) {
	var analyzed vision.Result
	if err := json.Unmarshal(row.Result, &analyzed); err != nil {
		return agentservice.FrameObservation{}, err
	}
	return agentservice.FrameObservation{
		VideoID: video, VideoTitle: title, VersionID: version, FrameID: row.FrameID, AnalysisID: row.AnalysisID,
		TimestampUS: row.TimestampUS, Kind: row.Kind, Text: analyzed.Text, Uncertain: analyzed.Uncertain,
	}, nil
}
