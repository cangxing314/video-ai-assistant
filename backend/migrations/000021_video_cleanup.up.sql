CREATE TABLE video_cleanup_jobs (
    video_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    request_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    status VARCHAR(16) NOT NULL DEFAULT 'pending',
    attempt_count BIGINT UNSIGNED NOT NULL DEFAULT 0,
    next_run_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    last_error_code VARCHAR(32) NULL,
    finished_at DATETIME(6) NULL,
    sources_done BOOLEAN NOT NULL DEFAULT FALSE,
    frame_after CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
    build_after CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
    INDEX idx_video_cleanup_due (status, next_run_at, video_id),
    FOREIGN KEY (video_id) REFERENCES videos(id)
) ENGINE=InnoDB;

CREATE TABLE frame_object_locks (
    sha256 CHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY
) ENGINE=InnoDB;

ALTER TABLE video_frames ADD INDEX idx_frame_object (sha256, version_id);

CREATE TABLE index_vector_writes (
    build_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    collection_name VARCHAR(191) NOT NULL,
    milvus_endpoint VARCHAR(512) NOT NULL,
    write_until DATETIME(6) NULL,
    INDEX idx_vector_write_version (version_id),
    FOREIGN KEY (version_id) REFERENCES video_versions(id)
) ENGINE=InnoDB;
