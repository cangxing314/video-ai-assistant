CREATE TABLE video_chapter_outlines (
    version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    generator VARCHAR(64) NOT NULL,
    items JSON NOT NULL,
    FOREIGN KEY (version_id) REFERENCES video_versions(id)
) ENGINE=InnoDB;

CREATE TABLE video_progress_heads (
    version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    seq BIGINT UNSIGNED NOT NULL,
    FOREIGN KEY (version_id) REFERENCES video_versions(id)
) ENGINE=InnoDB;

CREATE TABLE video_progress_events (
    version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    seq BIGINT UNSIGNED NOT NULL,
    event_type VARCHAR(32) NOT NULL,
    payload JSON NOT NULL,
    PRIMARY KEY (version_id, seq),
    FOREIGN KEY (version_id) REFERENCES video_progress_heads(version_id)
) ENGINE=InnoDB;

-- Versions that selected chapters before the chapter worker was introduced.
-- Older task state is available from the video snapshot on first connection.
START TRANSACTION;
INSERT INTO processing_tasks (id, owner_id, version_id, stage, config_sha256, dispatch_id)
SELECT UUID(), v.owner_id, vv.id, 'chapters', SHA2('chapters/transcript-outline/v1', 256), UUID()
FROM videos v
JOIN users u ON u.id = v.owner_id AND u.status = 'active'
JOIN video_versions vv ON vv.video_id = v.id
    AND (vv.id = v.active_version_id OR (v.active_version_id IS NULL AND vv.revision = 1))
WHERE v.deleted_at IS NULL
    AND EXISTS (SELECT 1 FROM segments s WHERE s.version_id = vv.id AND s.modality = 'transcript')
    AND (JSON_OVERLAPS(vv.processing_config->'$.processing_options', JSON_ARRAY('chapters', 'illustrated_note'))
        OR JSON_CONTAINS(vv.processing_config->'$.processing_plan.stages', JSON_OBJECT('stage', 'chapters'))
        OR EXISTS (SELECT 1 FROM version_processing_options o
            WHERE o.version_id = vv.id AND o.option_name IN ('chapters', 'illustrated_note')))
    AND NOT EXISTS (SELECT 1 FROM processing_tasks t WHERE t.version_id = vv.id AND t.stage = 'chapters');

INSERT INTO outbox_events (id, event_type, aggregate_id, payload)
SELECT t.dispatch_id, 'ingest.requested', t.id, JSON_OBJECT('task_id', t.id, 'version_id', t.version_id)
FROM processing_tasks t
WHERE t.stage = 'chapters' AND t.config_sha256 = SHA2('chapters/transcript-outline/v1', 256)
    AND t.dispatch_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM outbox_events o WHERE o.id = t.dispatch_id);
COMMIT;
