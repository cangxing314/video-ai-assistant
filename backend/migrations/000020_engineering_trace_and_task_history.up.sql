ALTER TABLE processing_tasks
    ADD COLUMN request_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ADD INDEX idx_tasks_owner_status_recent (owner_id, status, created_at, id);

ALTER TABLE runs ADD COLUMN request_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL;
