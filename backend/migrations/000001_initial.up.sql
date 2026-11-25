-- Initial schema. Execute against MYSQL_DATABASE. No sample users or secrets.
SET NAMES utf8mb4;
CREATE TABLE users (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 account VARCHAR(191) NOT NULL UNIQUE, password_hash VARCHAR(255) NOT NULL,
 status VARCHAR(24) NOT NULL DEFAULT 'active', created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6)
) ENGINE=InnoDB;
CREATE TABLE videos (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 title VARCHAR(255) NOT NULL, source_kind VARCHAR(24) NOT NULL,
 original_object_key VARCHAR(1024) NOT NULL, active_version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
 deleted_at DATETIME(6) NULL, created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
 INDEX idx_videos_owner_updated (owner_id, updated_at, id), FOREIGN KEY (owner_id) REFERENCES users(id)
) ENGINE=InnoDB;
CREATE TABLE video_versions (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 video_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 revision INT UNSIGNED NOT NULL, status VARCHAR(24) NOT NULL DEFAULT 'building',
 duration_ms BIGINT UNSIGNED NULL, content_sha256 CHAR(64) CHARACTER SET ascii NOT NULL,
 processing_config JSON NOT NULL, created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 UNIQUE KEY uk_video_revision (video_id, revision), FOREIGN KEY (video_id) REFERENCES videos(id)
) ENGINE=InnoDB;
CREATE TABLE artifacts (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 kind VARCHAR(32) NOT NULL, logical_key VARCHAR(191) NOT NULL,
 object_key VARCHAR(1024) NOT NULL, sha256 CHAR(64) CHARACTER SET ascii NOT NULL,
 metadata JSON NULL, created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 UNIQUE KEY uk_artifact_logical (version_id, kind, logical_key), FOREIGN KEY (version_id) REFERENCES video_versions(id)
) ENGINE=InnoDB;
CREATE TABLE segments (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 modality VARCHAR(24) NOT NULL, ordinal INT UNSIGNED NOT NULL,
 start_ms BIGINT UNSIGNED NOT NULL, end_ms BIGINT UNSIGNED NOT NULL,
 content LONGTEXT NOT NULL, artifact_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
 UNIQUE KEY uk_segment_ordinal (version_id, modality, ordinal),
 CHECK (end_ms > start_ms), FOREIGN KEY (version_id) REFERENCES video_versions(id),
 FOREIGN KEY (artifact_id) REFERENCES artifacts(id)
) ENGINE=InnoDB;
CREATE TABLE index_builds (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 modality VARCHAR(24) NOT NULL, execution_epoch BIGINT UNSIGNED NOT NULL,
 config_sha256 CHAR(64) CHARACTER SET ascii NOT NULL, config JSON NOT NULL,
 collection_name VARCHAR(191) NOT NULL, manifest JSON NOT NULL,
 status VARCHAR(24) NOT NULL DEFAULT 'building', expected_count INT UNSIGNED NOT NULL,
 created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 INDEX idx_build_version (version_id, modality, status), FOREIGN KEY (version_id) REFERENCES video_versions(id)
) ENGINE=InnoDB;
CREATE TABLE index_publications (
 version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 modality VARCHAR(24) NOT NULL, build_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 revision BIGINT UNSIGNED NOT NULL DEFAULT 1,
 PRIMARY KEY (version_id, modality), FOREIGN KEY (version_id) REFERENCES video_versions(id),
 FOREIGN KEY (build_id) REFERENCES index_builds(id)
) ENGINE=InnoDB;
CREATE TABLE processing_tasks (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 stage VARCHAR(48) NOT NULL, config_sha256 CHAR(64) CHARACTER SET ascii NOT NULL,
 status VARCHAR(24) NOT NULL DEFAULT 'queued', execution_epoch BIGINT UNSIGNED NOT NULL DEFAULT 0,
 attempt_count INT UNSIGNED NOT NULL DEFAULT 0, cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
 next_retry_at DATETIME(6) NULL, lease_expires_at DATETIME(6) NULL, error_code VARCHAR(64) NULL,
 created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 UNIQUE KEY uk_task_stage (version_id, stage, config_sha256), INDEX idx_task_retry (status, next_retry_at),
 FOREIGN KEY (owner_id) REFERENCES users(id), FOREIGN KEY (version_id) REFERENCES video_versions(id)
) ENGINE=InnoDB;
CREATE TABLE task_attempts (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 task_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 attempt_no INT UNSIGNED NOT NULL, execution_epoch BIGINT UNSIGNED NOT NULL,
 status VARCHAR(24) NOT NULL, started_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 heartbeat_at DATETIME(6) NULL, finished_at DATETIME(6) NULL, error_detail JSON NULL,
 UNIQUE KEY uk_task_attempt (task_id, attempt_no), FOREIGN KEY (task_id) REFERENCES processing_tasks(id)
) ENGINE=InnoDB;
CREATE TABLE outbox_events (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 event_type VARCHAR(64) NOT NULL, aggregate_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 payload JSON NOT NULL, status VARCHAR(24) NOT NULL DEFAULT 'pending',
 attempt_count INT UNSIGNED NOT NULL DEFAULT 0, next_retry_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 dispatched_at DATETIME(6) NULL, created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 INDEX idx_outbox_dispatch (status, next_retry_at, id)
) ENGINE=InnoDB;
CREATE TABLE idempotency_records (
 owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 scope VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 request_key VARCHAR(191) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 request_sha256 CHAR(64) CHARACTER SET ascii NOT NULL,
 resource_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 expires_at DATETIME(6) NULL, PRIMARY KEY (owner_id, scope, request_key),
 FOREIGN KEY (owner_id) REFERENCES users(id)
) ENGINE=InnoDB;
CREATE TABLE conversations (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 video_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 next_message_seq BIGINT UNSIGNED NOT NULL DEFAULT 1, active_run_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
 created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 INDEX idx_conversation_video (owner_id, video_id, created_at),
 FOREIGN KEY (owner_id) REFERENCES users(id), FOREIGN KEY (video_id) REFERENCES videos(id),
 FOREIGN KEY (version_id) REFERENCES video_versions(id)
) ENGINE=InnoDB;
CREATE TABLE runs (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 conversation_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
 version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 kind VARCHAR(32) NOT NULL, status VARCHAR(32) NOT NULL DEFAULT 'queued',
 execution_epoch BIGINT UNSIGNED NOT NULL DEFAULT 0, graph_revision VARCHAR(64) NOT NULL,
 input_snapshot JSON NOT NULL, limits JSON NOT NULL, usage_json JSON NULL,
 next_event_seq BIGINT UNSIGNED NOT NULL DEFAULT 1, cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
 created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6), finished_at DATETIME(6) NULL,
 INDEX idx_runs_owner (owner_id, created_at, id), INDEX idx_runs_status (status, created_at),
 FOREIGN KEY (owner_id) REFERENCES users(id), FOREIGN KEY (version_id) REFERENCES video_versions(id),
 FOREIGN KEY (conversation_id) REFERENCES conversations(id)
) ENGINE=InnoDB;
CREATE TABLE messages (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 conversation_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 run_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
 seq BIGINT UNSIGNED NOT NULL, role VARCHAR(24) NOT NULL, body LONGTEXT NOT NULL,
 status VARCHAR(24) NOT NULL, created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 UNIQUE KEY uk_message_seq (conversation_id, seq), FOREIGN KEY (conversation_id) REFERENCES conversations(id),
 FOREIGN KEY (run_id) REFERENCES runs(id)
) ENGINE=InnoDB;
CREATE TABLE run_steps (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 run_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 execution_epoch BIGINT UNSIGNED NOT NULL, step_key VARCHAR(191) NOT NULL,
 agent VARCHAR(32) NULL, tool_name VARCHAR(64) NULL, status VARCHAR(24) NOT NULL,
 duration_ms BIGINT UNSIGNED NULL, details JSON NULL,
 UNIQUE KEY uk_run_step (run_id, execution_epoch, step_key), FOREIGN KEY (run_id) REFERENCES runs(id)
) ENGINE=InnoDB;
CREATE TABLE run_events (
 run_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 seq BIGINT UNSIGNED NOT NULL, event_type VARCHAR(64) NOT NULL, payload JSON NOT NULL,
 created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 PRIMARY KEY (run_id, seq), FOREIGN KEY (run_id) REFERENCES runs(id)
) ENGINE=InnoDB;
CREATE TABLE generated_outputs (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 run_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 kind VARCHAR(32) NOT NULL, body JSON NOT NULL, created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 UNIQUE KEY uk_run_output (run_id, kind), FOREIGN KEY (run_id) REFERENCES runs(id)
) ENGINE=InnoDB;
CREATE TABLE notes (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 source_output_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 title VARCHAR(255) NOT NULL, body_markdown LONGTEXT NOT NULL, evidence_refs JSON NOT NULL,
 revision BIGINT UNSIGNED NOT NULL DEFAULT 1,
 updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
 FOREIGN KEY (owner_id) REFERENCES users(id), FOREIGN KEY (source_output_id) REFERENCES generated_outputs(id)
) ENGINE=InnoDB;
CREATE TABLE eval_datasets (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 name VARCHAR(191) NOT NULL, created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 FOREIGN KEY (owner_id) REFERENCES users(id)
) ENGINE=InnoDB;
CREATE TABLE eval_dataset_versions (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 dataset_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 revision INT UNSIGNED NOT NULL, sha256 CHAR(64) CHARACTER SET ascii NOT NULL,
 case_count INT UNSIGNED NOT NULL, created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 UNIQUE KEY uk_dataset_revision (dataset_id, revision), FOREIGN KEY (dataset_id) REFERENCES eval_datasets(id)
) ENGINE=InnoDB;
CREATE TABLE eval_cases (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 dataset_version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 case_key VARCHAR(191) NOT NULL, category VARCHAR(32) NOT NULL, payload JSON NOT NULL,
 UNIQUE KEY uk_eval_case (dataset_version_id, case_key), FOREIGN KEY (dataset_version_id) REFERENCES eval_dataset_versions(id)
) ENGINE=InnoDB;
CREATE TABLE eval_experiments (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 dataset_version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 status VARCHAR(32) NOT NULL DEFAULT 'queued', config_snapshot JSON NOT NULL,
 config_sha256 CHAR(64) CHARACTER SET ascii NOT NULL, created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 INDEX idx_experiment_owner (owner_id, created_at, id), FOREIGN KEY (owner_id) REFERENCES users(id),
 FOREIGN KEY (dataset_version_id) REFERENCES eval_dataset_versions(id)
) ENGINE=InnoDB;
CREATE TABLE eval_results (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 experiment_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 case_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 attempt_no INT UNSIGNED NOT NULL, run_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
 status VARCHAR(24) NOT NULL, output_json JSON NULL, error_detail JSON NULL,
 UNIQUE KEY uk_eval_attempt (experiment_id, case_id, attempt_no),
 FOREIGN KEY (experiment_id) REFERENCES eval_experiments(id), FOREIGN KEY (case_id) REFERENCES eval_cases(id),
 FOREIGN KEY (run_id) REFERENCES runs(id)
) ENGINE=InnoDB;
CREATE TABLE eval_scores (
 id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 result_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 scorer_revision VARCHAR(64) NOT NULL, method VARCHAR(24) NOT NULL,
 metric VARCHAR(64) NOT NULL, score DOUBLE NULL, details JSON NULL,
 FOREIGN KEY (result_id) REFERENCES eval_results(id)
) ENGINE=InnoDB;
-- Cross-row ownership/version membership checks remain mandatory in Go transactions.
-- Publication pointers intentionally avoid cyclic FKs; Go checks source + target membership.

