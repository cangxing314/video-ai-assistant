ALTER TABLE runs ADD COLUMN deadline_at DATETIME(6) NULL;

UPDATE runs SET deadline_at = TIMESTAMPADD(SECOND, 600, created_at) WHERE deadline_at IS NULL;

ALTER TABLE run_attempts ADD COLUMN heartbeat_at DATETIME(6) NULL;
