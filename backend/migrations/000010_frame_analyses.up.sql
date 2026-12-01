CREATE TABLE video_frame_analyses (
    task_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    frame_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    kind VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    input_key CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    result JSON NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    UNIQUE KEY uk_frame_analysis_input (frame_id, kind, input_key),
    KEY idx_frame_analyses (frame_id, kind, created_at, task_id),
    CHECK (kind IN ('ocr', 'describe')),
    FOREIGN KEY (task_id) REFERENCES processing_tasks(id),
    FOREIGN KEY (frame_id) REFERENCES video_frames(id)
) ENGINE=InnoDB;
