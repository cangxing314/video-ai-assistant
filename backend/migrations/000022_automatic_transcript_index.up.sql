ALTER TABLE processing_tasks
    ADD COLUMN index_build_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ADD CONSTRAINT fk_task_index_build FOREIGN KEY (index_build_id) REFERENCES index_builds(id);

ALTER TABLE model_call_reservations DROP CHECK chk_model_call_scope;
ALTER TABLE model_call_reservations ADD CONSTRAINT chk_model_call_scope CHECK (
    (task_id IS NOT NULL AND task_attempt_id IS NOT NULL AND run_id IS NULL AND execution_epoch IS NULL AND step_key IS NULL)
    OR (task_id IS NULL AND task_attempt_id IS NULL AND run_id IS NOT NULL AND execution_epoch IS NOT NULL AND step_key IS NOT NULL)
);
