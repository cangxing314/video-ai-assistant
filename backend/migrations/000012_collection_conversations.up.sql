ALTER TABLE collection_items
    ADD COLUMN membership_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL;

-- Existing rows already have one unique video per collection. New memberships get fresh IDs from Go.
UPDATE collection_items SET membership_id = video_id WHERE membership_id IS NULL;

ALTER TABLE collection_items
    MODIFY membership_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    ADD UNIQUE KEY uk_collection_membership (collection_id, membership_id);

ALTER TABLE conversations
    MODIFY video_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    MODIFY version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ADD COLUMN scope_type VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'video',
    ADD COLUMN collection_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ADD COLUMN collection_revision BIGINT UNSIGNED NULL,
    ADD FOREIGN KEY (collection_id) REFERENCES collections(id),
    ADD CONSTRAINT chk_conversation_scope CHECK (
        (scope_type = 'video' AND video_id IS NOT NULL AND version_id IS NOT NULL
            AND collection_id IS NULL AND collection_revision IS NULL)
        OR
        (scope_type = 'collection' AND video_id IS NULL AND version_id IS NULL
            AND collection_id IS NOT NULL AND collection_revision IS NOT NULL AND collection_revision > 0)
    );

CREATE TABLE conversation_collection_members (
    conversation_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    membership_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    video_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NULL,
    position BIGINT UNSIGNED NOT NULL,
    PRIMARY KEY (conversation_id, video_id),
    UNIQUE KEY uk_conversation_member_position (conversation_id, position),
    FOREIGN KEY (conversation_id) REFERENCES conversations(id) ON DELETE CASCADE,
    FOREIGN KEY (video_id) REFERENCES videos(id),
    FOREIGN KEY (video_id, version_id) REFERENCES video_versions(video_id, id),
    CHECK (position > 0)
) ENGINE=InnoDB;
