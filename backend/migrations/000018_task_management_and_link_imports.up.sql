ALTER TABLE import_batches ADD INDEX idx_import_batches_owner_recent (owner_id, created_at, id);
ALTER TABLE processing_tasks ADD INDEX idx_tasks_owner_recent (owner_id, created_at, id);

CREATE TABLE link_imports (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    source_url VARCHAR(255) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    status VARCHAR(24) CHARACTER SET ascii NOT NULL,
    title VARCHAR(255) NULL,
    video_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    error_code VARCHAR(64) CHARACTER SET ascii NULL,
    deadline_at DATETIME(6) NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    finished_at DATETIME(6) NULL,
    INDEX idx_link_import_owner_recent (owner_id, created_at, id),
    FOREIGN KEY (owner_id) REFERENCES users(id),
    FOREIGN KEY (video_id) REFERENCES videos(id),
    CHECK (status IN ('downloading', 'succeeded', 'failed')),
    CHECK ((status = 'succeeded') = (video_id IS NOT NULL)),
    CHECK ((status = 'failed') = (error_code IS NOT NULL))
) ENGINE=InnoDB DEFAULT CHARACTER SET utf8mb4;
