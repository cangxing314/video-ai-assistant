CREATE TABLE web_sources (
    run_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    url VARCHAR(2048) NOT NULL,
    title VARCHAR(512) NOT NULL DEFAULT '',
    excerpt VARCHAR(4096) NOT NULL,
    fetched_at DATETIME(6) NOT NULL,
    PRIMARY KEY (run_id, id),
    FOREIGN KEY (run_id) REFERENCES runs(id) ON DELETE CASCADE,
    CHECK (CHAR_LENGTH(TRIM(excerpt)) > 0)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
