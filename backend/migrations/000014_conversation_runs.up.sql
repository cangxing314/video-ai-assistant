ALTER TABLE runs
    MODIFY version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ADD CONSTRAINT chk_run_scope CHECK (conversation_id IS NOT NULL OR version_id IS NOT NULL);
