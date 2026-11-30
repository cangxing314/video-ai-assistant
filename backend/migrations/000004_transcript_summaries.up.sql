CREATE TABLE transcript_summaries (
    version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    input_key CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    transcript_sha256 CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    requested_model TEXT NOT NULL,
    model MEDIUMTEXT NOT NULL,
    prompt_revision INT UNSIGNED NOT NULL,
    segment_count INT UNSIGNED NOT NULL,
    summary_text MEDIUMTEXT NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    PRIMARY KEY (version_id, input_key),
    FOREIGN KEY (version_id) REFERENCES video_versions(id),
    CHECK (prompt_revision > 0 AND segment_count > 0 AND CHAR_LENGTH(summary_text) > 0)
) ENGINE=InnoDB DEFAULT CHARACTER SET utf8mb4;
