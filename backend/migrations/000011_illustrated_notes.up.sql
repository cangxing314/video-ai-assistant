CREATE TABLE video_illustrated_notes (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
    document JSON NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    FOREIGN KEY (version_id) REFERENCES video_chapter_selections(version_id)
) ENGINE=InnoDB;

START TRANSACTION;
INSERT INTO processing_tasks (id, owner_id, version_id, stage, config_sha256, dispatch_id)
SELECT UUID(), v.owner_id, vv.id, 'illustrated_note', SHA2('illustrated-note/v1', 256), UUID()
FROM videos v
JOIN users u ON u.id = v.owner_id AND u.status = 'active'
JOIN video_versions vv ON vv.video_id = v.id
    AND (vv.id = v.active_version_id OR (v.active_version_id IS NULL AND vv.revision = 1))
JOIN video_chapter_selections c ON c.version_id = vv.id
WHERE v.deleted_at IS NULL AND NOT EXISTS (SELECT 1 FROM processing_tasks t
    WHERE t.version_id = vv.id AND t.stage = 'illustrated_note');

INSERT INTO outbox_events (id, event_type, aggregate_id, payload)
SELECT t.dispatch_id, 'ingest.requested', t.id, JSON_OBJECT('task_id', t.id, 'version_id', t.version_id)
FROM processing_tasks t
WHERE t.stage = 'illustrated_note' AND t.config_sha256 = SHA2('illustrated-note/v1', 256)
    AND t.dispatch_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM outbox_events o WHERE o.id = t.dispatch_id);
COMMIT;
