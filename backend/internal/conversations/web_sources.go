package conversations

import (
	"context"
	"net/url"
	"time"
)

type WebSource struct {
	Kind      string    `json:"kind"`
	RunID     string    `json:"run_id"`
	SourceID  string    `json:"source_id" gorm:"column:id"`
	URL       string    `json:"url"`
	Title     string    `json:"title"`
	Excerpt   string    `json:"excerpt"`
	FetchedAt time.Time `json:"fetched_at"`
}

// GetWebSource reads the stored excerpt for an authorized conversation run.
func (r *Repository) GetWebSource(ctx context.Context, owner, run, source string) (WebSource, error) {
	var result WebSource
	// A run-wide excerpt has no member attribution. Revoke it if a captured member becomes inaccessible.
	err := r.db.WithContext(ctx).Table("web_sources AS w").
		Select("w.id, w.run_id, w.url, w.title, w.excerpt, w.fetched_at").
		Joins("JOIN runs AS r ON r.id = w.run_id").
		Joins("JOIN users AS u ON u.id = r.owner_id AND u.status = 'active'").
		Joins("JOIN conversations AS c ON c.id = r.conversation_id AND c.owner_id = r.owner_id").
		Joins("LEFT JOIN video_versions AS pinned ON pinned.id = r.version_id AND pinned.id = c.version_id AND pinned.video_id = c.video_id").
		Joins("LEFT JOIN videos AS video ON video.id = pinned.video_id AND video.owner_id = c.owner_id AND video.deleted_at IS NULL").
		Joins("LEFT JOIN collections AS k ON k.id = c.collection_id AND k.owner_id = c.owner_id").
		Where("r.owner_id = ? AND w.run_id = ? AND w.id = ?", owner, run, source).
		Where(`((c.scope_type = 'video' AND video.id IS NOT NULL)
			OR (c.scope_type = 'collection' AND k.id IS NOT NULL AND NOT EXISTS (
				SELECT 1 FROM conversation_collection_members AS sm
				LEFT JOIN collection_items AS m ON ` + snapshotMembership + `
				LEFT JOIN videos AS v ON ` + liveSnapshotVideo + `
				WHERE sm.conversation_id = c.id AND v.id IS NULL
			)))`).Take(&result).Error
	if err != nil {
		return WebSource{}, notFound(err)
	}

	// Stored links are returned to clients for display. This endpoint never opens them.
	link, err := url.Parse(result.URL)
	if err != nil || (link.Scheme != "http" && link.Scheme != "https") || link.Hostname() == "" || link.User != nil {
		return WebSource{}, ErrNotFound
	}
	result.Kind = "web"
	result.FetchedAt = result.FetchedAt.UTC()
	return result, nil
}
