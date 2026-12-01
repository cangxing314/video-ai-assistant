package agentservice

type FrameObservation struct {
	VideoID     string `json:"video_id"`
	VideoTitle  string `json:"video_title"`
	VersionID   string `json:"version_id"`
	FrameID     string `json:"frame_id"`
	AnalysisID  string `json:"analysis_id"`
	TimestampUS int64  `json:"timestamp_us"`
	Kind        string `json:"kind"`
	Text        string `json:"text"`
	Uncertain   bool   `json:"uncertain"`
}

type FrameCitation struct {
	FrameObservation
	EvidenceURL string `json:"evidence_url"`
}

type RoleReport struct {
	Role         string   `json:"role"`
	TaskID       string   `json:"task_id"`
	Dependencies []string `json:"dependencies"`
	Status       string   `json:"status"`
	EvidenceIDs  []string `json:"evidence_ids"`
	Limitation   *string  `json:"limitation"`
}

type EvidenceConflict struct {
	VideoID            string `json:"video_id"`
	VersionID          string `json:"version_id"`
	Topic              string `json:"topic"`
	SubtitleEvidenceID string `json:"subtitle_evidence_id"`
	FrameAnalysisID    string `json:"frame_analysis_id"`
	SubtitleValue      string `json:"subtitle_value"`
	VisualValue        string `json:"visual_value"`
}

type CollaborationReport struct {
	Roles          []RoleReport       `json:"roles"`
	Frames         []FrameCitation    `json:"frames"`
	Conflicts      []EvidenceConflict `json:"conflicts"`
	FollowUpRounds int                `json:"follow_up_rounds"`
}
