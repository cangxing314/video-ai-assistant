CREATE TABLE model_quota_guard (
    id TINYINT UNSIGNED PRIMARY KEY
) ENGINE=InnoDB;
INSERT INTO model_quota_guard (id) VALUES (1);

CREATE TABLE model_call_reservations (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    task_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    model TEXT NOT NULL,
    status VARCHAR(16) NOT NULL DEFAULT 'reserved',
    estimated_tokens BIGINT NOT NULL,
    actual_tokens BIGINT NULL,
    usage_source VARCHAR(16) NULL,
    provider_request_id VARCHAR(512) NOT NULL DEFAULT '',
    reserved_at DATETIME(6) NOT NULL,
    deadline_at DATETIME(6) NOT NULL,
    KEY idx_model_deadline (status, deadline_at),
    KEY idx_model_budget (reserved_at, owner_id),
    KEY idx_model_task (task_id, status),
    FOREIGN KEY (id) REFERENCES task_attempts(id),
    FOREIGN KEY (task_id) REFERENCES processing_tasks(id),
    FOREIGN KEY (owner_id) REFERENCES users(id),
    CHECK (status IN ('reserved', 'unknown', 'settled')),
    CHECK (estimated_tokens > 0 AND (actual_tokens IS NULL OR actual_tokens >= 0))
) ENGINE=InnoDB DEFAULT CHARACTER SET utf8mb4;

CREATE TABLE usage_events (
    reservation_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    status VARCHAR(16) NOT NULL,
    tokens BIGINT NOT NULL,
    usage_source VARCHAR(16) NOT NULL,
    recorded_at DATETIME(6) NOT NULL,
    PRIMARY KEY (reservation_id, status),
    FOREIGN KEY (reservation_id) REFERENCES model_call_reservations(id)
) ENGINE=InnoDB;
