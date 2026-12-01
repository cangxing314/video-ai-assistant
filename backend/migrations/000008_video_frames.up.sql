CREATE TABLE video_frames (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    timestamp_us BIGINT UNSIGNED NOT NULL,
    sha256 CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    width SMALLINT UNSIGNED NOT NULL,
    height SMALLINT UNSIGNED NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    UNIQUE KEY uk_frame_position (version_id, timestamp_us),
    KEY idx_version_frame_created (version_id, created_at, id),
    CHECK (width > 0 AND height > 0),
    FOREIGN KEY (version_id) REFERENCES video_versions(id)
) ENGINE=InnoDB;
