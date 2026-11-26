ALTER TABLE processing_tasks
    ADD COLUMN dispatch_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ADD COLUMN retry_count SMALLINT UNSIGNED NOT NULL DEFAULT 0,
    ADD INDEX idx_task_lease (status, lease_expires_at, id),
    ADD INDEX idx_task_dispatch (dispatch_id);

ALTER TABLE outbox_events ADD INDEX idx_outbox_aggregate (event_type, aggregate_id);

UPDATE processing_tasks AS task
JOIN (
    SELECT aggregate_id, MIN(id) AS event_id
    FROM outbox_events WHERE event_type = 'ingest.requested' GROUP BY aggregate_id
) AS event ON event.aggregate_id = task.id
SET task.dispatch_id = event.event_id
WHERE task.stage = 'ingest_prepare' AND task.dispatch_id IS NULL;
