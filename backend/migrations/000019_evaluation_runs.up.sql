ALTER TABLE eval_cases
    ADD COLUMN ordinal INT UNSIGNED NOT NULL DEFAULT 0,
    ADD COLUMN video_version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ADD CONSTRAINT fk_eval_case_video_version FOREIGN KEY (video_version_id) REFERENCES video_versions(id),
    ADD INDEX idx_eval_case_order (dataset_version_id, ordinal);

ALTER TABLE runs ADD INDEX idx_run_kind_status (kind, status, created_at, id);

ALTER TABLE eval_scores ADD UNIQUE KEY uk_eval_score_identity (result_id, scorer_revision, method, metric);
