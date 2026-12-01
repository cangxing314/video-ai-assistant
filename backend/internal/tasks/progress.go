package tasks

import "gorm.io/gorm"

// A per-version row lock holds sequence allocation until the business transaction
// commits. A reader cannot observe a later event before an earlier one commits.
func recordProgress(tx *gorm.DB, version, eventType, payload string) error {
	if err := tx.Exec(`INSERT INTO video_progress_heads (version_id, seq) VALUES (?, 1)
		ON DUPLICATE KEY UPDATE seq = seq + 1`, version).Error; err != nil {
		return err
	}
	return tx.Exec(`INSERT INTO video_progress_events (version_id, seq, event_type, payload)
		SELECT version_id, seq, ?, ? FROM video_progress_heads WHERE version_id = ?`, eventType, payload, version).Error
}

func recordTaskProgress(tx *gorm.DB, version, taskID string) error {
	var task Task
	if err := tx.Table("processing_tasks").Where("id = ?", taskID).Take(&task).Error; err != nil {
		return err
	}
	return recordProgress(tx, version, "task.changed", string(marshalJSON(task)))
}

func RecordOptionsChanged(tx *gorm.DB, version string) error {
	return recordProgress(tx, version, "options.changed", "{}")
}
