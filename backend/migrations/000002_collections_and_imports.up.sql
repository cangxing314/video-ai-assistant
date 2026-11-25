CREATE TABLE collections (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    title VARCHAR(255) NOT NULL,
    revision BIGINT UNSIGNED NOT NULL DEFAULT 1,
    next_position BIGINT UNSIGNED NOT NULL DEFAULT 1,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    UNIQUE KEY uk_collections_owner_id (owner_id, id),
    INDEX idx_collections_owner_updated (owner_id, updated_at, id),
    FOREIGN KEY (owner_id) REFERENCES users(id),
    CHECK (revision > 0 AND next_position > 0)
) ENGINE=InnoDB;

ALTER TABLE videos ADD UNIQUE KEY uk_videos_owner_id (owner_id, id);
ALTER TABLE video_versions ADD UNIQUE KEY uk_versions_video_id (video_id, id);

CREATE TABLE collection_items (
    owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    collection_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    video_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    position BIGINT UNSIGNED NOT NULL,
    PRIMARY KEY (collection_id, video_id),
    UNIQUE KEY uk_collection_position (collection_id, position),
    FOREIGN KEY (owner_id, collection_id) REFERENCES collections(owner_id, id),
    FOREIGN KEY (owner_id, video_id) REFERENCES videos(owner_id, id),
    CHECK (position > 0)
) ENGINE=InnoDB;

CREATE TABLE upload_intents (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    staging_object_key VARCHAR(1024) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    content_type VARCHAR(64) CHARACTER SET ascii NOT NULL,
    size_bytes BIGINT UNSIGNED NOT NULL,
    content_sha256 VARBINARY(32) NOT NULL,
    expires_at DATETIME(6) NOT NULL,
    confirmed_video_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    source_object_key VARCHAR(1024) CHARACTER SET ascii COLLATE ascii_bin NULL,
    UNIQUE KEY uk_upload_owner_id (owner_id, id),
    UNIQUE KEY uk_upload_confirmed_video (id, confirmed_video_id),
    UNIQUE KEY uk_upload_staging_key (staging_object_key),
    UNIQUE KEY uk_upload_source_key (source_object_key),
    INDEX idx_upload_expiry (expires_at, id),
    FOREIGN KEY (owner_id) REFERENCES users(id),
    FOREIGN KEY (owner_id, confirmed_video_id) REFERENCES videos(owner_id, id),
    CHECK (size_bytes > 0 AND OCTET_LENGTH(content_sha256) = 32),
    CHECK ((confirmed_video_id IS NULL) = (source_object_key IS NULL)),
    CHECK (source_object_key IS NULL OR source_object_key <> staging_object_key)
) ENGINE=InnoDB;

CREATE TABLE video_version_sources (
    version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    video_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    upload_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    UNIQUE KEY uk_version_source_upload (version_id, upload_id),
    FOREIGN KEY (video_id, version_id) REFERENCES video_versions(video_id, id),
    FOREIGN KEY (owner_id, video_id) REFERENCES videos(owner_id, id),
    FOREIGN KEY (owner_id, upload_id) REFERENCES upload_intents(owner_id, id),
    FOREIGN KEY (upload_id, video_id) REFERENCES upload_intents(id, confirmed_video_id)
) ENGINE=InnoDB;

CREATE TABLE import_batches (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    collection_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    first_position BIGINT UNSIGNED NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    UNIQUE KEY uk_import_batch_owner_id (owner_id, id),
    INDEX idx_import_batches_collection (collection_id, created_at, id),
    FOREIGN KEY (owner_id, collection_id) REFERENCES collections(owner_id, id),
    CHECK (first_position > 0)
) ENGINE=InnoDB;

CREATE TABLE import_items (
    id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    owner_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    batch_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    upload_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ordinal SMALLINT UNSIGNED NOT NULL,
    title VARCHAR(255) NOT NULL,
    source_kind ENUM('video', 'subtitle') NOT NULL,
    processing_options JSON NOT NULL,
    status VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'awaiting_upload',
    error_code VARCHAR(64) NULL,
    updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    UNIQUE KEY uk_import_item_upload (upload_id),
    UNIQUE KEY uk_import_item_position (batch_id, ordinal),
    FOREIGN KEY (owner_id, batch_id) REFERENCES import_batches(owner_id, id),
    FOREIGN KEY (owner_id, upload_id) REFERENCES upload_intents(owner_id, id),
    FOREIGN KEY (version_id, upload_id) REFERENCES video_version_sources(version_id, upload_id),
    CHECK (ordinal BETWEEN 1 AND 10),
    CHECK (JSON_TYPE(processing_options) = 'ARRAY' AND JSON_LENGTH(processing_options) BETWEEN 1 AND 5),
    CHECK (status IN (
        'awaiting_upload', 'queued', 'running', 'retry_wait', 'succeeded',
        'failed', 'cancel_requested', 'cancelled'
    )),
    CHECK (status <> 'awaiting_upload' OR version_id IS NULL),
    CHECK (status IN ('awaiting_upload', 'failed', 'cancelled') OR version_id IS NOT NULL)
) ENGINE=InnoDB;
