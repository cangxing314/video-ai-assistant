CREATE TABLE run_attempts (
    run_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    execution_epoch BIGINT UNSIGNED NOT NULL,
    graph_revision VARCHAR(64) NOT NULL,
    status VARCHAR(32) NOT NULL DEFAULT 'running',
    started_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    finished_at DATETIME(6) NULL,
    accepted_checkpoint_sha256 CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    PRIMARY KEY (run_id, execution_epoch),
    FOREIGN KEY (run_id) REFERENCES runs(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARACTER SET utf8mb4;

CREATE TABLE run_web_searches (
    run_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    execution_epoch BIGINT UNSIGNED NOT NULL,
    query VARCHAR(2000) NOT NULL,
    status VARCHAR(24) NOT NULL,
    dispatched_at DATETIME(6) NULL,
    PRIMARY KEY (run_id, execution_epoch),
    FOREIGN KEY (run_id, execution_epoch) REFERENCES run_attempts(run_id, execution_epoch) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARACTER SET utf8mb4;

ALTER TABLE web_sources ADD COLUMN execution_epoch BIGINT UNSIGNED NULL;

ALTER TABLE model_call_reservations
    DROP FOREIGN KEY model_call_reservations_ibfk_1,
    MODIFY COLUMN task_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ADD COLUMN task_attempt_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ADD COLUMN run_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ADD COLUMN execution_epoch BIGINT UNSIGNED NULL,
    ADD COLUMN step_key VARCHAR(191) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ADD CONSTRAINT fk_model_task_attempt FOREIGN KEY (task_attempt_id) REFERENCES task_attempts(id),
    ADD CONSTRAINT fk_model_run_attempt FOREIGN KEY (run_id, execution_epoch) REFERENCES run_attempts(run_id, execution_epoch),
    ADD UNIQUE KEY uk_model_run_step (run_id, execution_epoch, step_key);

UPDATE model_call_reservations SET task_attempt_id = id;

ALTER TABLE model_call_reservations ADD CONSTRAINT chk_model_call_scope CHECK (
    (task_id IS NOT NULL AND task_attempt_id IS NOT NULL AND task_attempt_id = id AND run_id IS NULL AND execution_epoch IS NULL AND step_key IS NULL)
    OR (task_id IS NULL AND task_attempt_id IS NULL AND run_id IS NOT NULL AND execution_epoch IS NOT NULL AND step_key IS NOT NULL)
);
