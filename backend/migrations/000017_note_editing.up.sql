ALTER TABLE notes
    MODIFY COLUMN source_output_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ADD COLUMN illustrated_note_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ADD UNIQUE KEY uk_note_illustrated (illustrated_note_id),
    ADD CONSTRAINT fk_note_illustrated FOREIGN KEY (illustrated_note_id) REFERENCES video_illustrated_notes(id),
    ADD CONSTRAINT chk_note_source CHECK (source_output_id IS NOT NULL OR illustrated_note_id IS NOT NULL);

CREATE TABLE note_proposals (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    note_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    kind VARCHAR(24) NOT NULL,
    chapter_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    base_revision BIGINT UNSIGNED NOT NULL,
    status VARCHAR(24) NOT NULL,
    start_offset INT UNSIGNED NOT NULL,
    end_offset INT UNSIGNED NOT NULL,
    original_markdown LONGTEXT NOT NULL,
    replacement_markdown LONGTEXT NOT NULL,
    source_type VARCHAR(32) NOT NULL,
    error_code VARCHAR(40) NULL,
    applied_revision BIGINT UNSIGNED NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    INDEX idx_note_proposals (note_id, created_at),
    FOREIGN KEY (id) REFERENCES runs(id),
    FOREIGN KEY (note_id) REFERENCES notes(id),
    CHECK (kind IN ('rewrite_selection','regenerate_chapter')),
    CHECK (status IN ('generating','ready','failed','applied'))
) ENGINE=InnoDB DEFAULT CHARACTER SET utf8mb4;

CREATE TABLE note_answer_attachments (
    note_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    run_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    added_revision BIGINT UNSIGNED NOT NULL,
    answer_snapshot JSON NOT NULL,
    PRIMARY KEY (note_id, run_id),
    INDEX idx_note_answer_order (note_id, added_revision),
    FOREIGN KEY (note_id) REFERENCES notes(id),
    FOREIGN KEY (run_id) REFERENCES runs(id)
) ENGINE=InnoDB;
