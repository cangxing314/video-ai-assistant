ALTER TABLE video_illustrated_notes
    DROP FOREIGN KEY video_illustrated_notes_ibfk_1,
    ADD CONSTRAINT fk_notes_chapter_outline
        FOREIGN KEY (version_id) REFERENCES video_chapter_outlines(version_id);
