CREATE TABLE video_chapter_selections (
    version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    generator VARCHAR(64) NOT NULL,
    items JSON NOT NULL,
    FOREIGN KEY (version_id) REFERENCES video_chapter_outlines(version_id)
) ENGINE=InnoDB;

START TRANSACTION;
INSERT INTO processing_tasks (id, owner_id, version_id, stage, config_sha256, dispatch_id)
SELECT UUID(), v.owner_id, vv.id, 'collect_visual_evidence', SHA2('chapter-frames/v1', 256), UUID()
FROM videos v
JOIN users u ON u.id = v.owner_id AND u.status = 'active'
JOIN video_versions vv ON vv.video_id = v.id
    AND (vv.id = v.active_version_id OR (v.active_version_id IS NULL AND vv.revision = 1))
JOIN video_chapter_outlines c ON c.version_id = vv.id
JOIN video_version_sources s ON s.version_id = vv.id AND s.video_id = v.id AND s.owner_id = v.owner_id
JOIN upload_intents i ON i.id = s.upload_id AND i.owner_id = s.owner_id AND i.confirmed_video_id = v.id
WHERE v.deleted_at IS NULL AND i.content_type = 'video/mp4' AND i.source_object_key IS NOT NULL
    AND (JSON_CONTAINS(vv.processing_config->'$.processing_options', '"illustrated_note"')
        OR JSON_CONTAINS(vv.processing_config->'$.processing_plan.stages', JSON_OBJECT('stage', 'collect_visual_evidence'))
        OR EXISTS (SELECT 1 FROM version_processing_options o
            WHERE o.version_id = vv.id AND o.option_name = 'illustrated_note'))
    AND NOT EXISTS (SELECT 1 FROM processing_tasks t
        WHERE t.version_id = vv.id AND t.stage = 'collect_visual_evidence');

INSERT INTO outbox_events (id, event_type, aggregate_id, payload)
SELECT t.dispatch_id, 'ingest.requested', t.id, JSON_OBJECT('task_id', t.id, 'version_id', t.version_id)
FROM processing_tasks t
WHERE t.stage = 'collect_visual_evidence' AND t.config_sha256 = SHA2('chapter-frames/v1', 256)
    AND t.dispatch_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM outbox_events o WHERE o.id = t.dispatch_id);
COMMIT;
