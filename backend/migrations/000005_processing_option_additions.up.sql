CREATE TABLE version_processing_options (
    version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    option_name VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    PRIMARY KEY (version_id, option_name),
    FOREIGN KEY (version_id) REFERENCES video_versions(id)
) ENGINE=InnoDB;
