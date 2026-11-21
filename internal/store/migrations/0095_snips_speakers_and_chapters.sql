-- 0095 Snip 增强、说话人实名确认映射、原厂时间轴章节与导入链接元数据
ALTER TABLE learning_excerpts ADD COLUMN note TEXT NOT NULL DEFAULT '';
ALTER TABLE learning_excerpts ADD COLUMN tags_json TEXT NOT NULL DEFAULT '[]' CHECK(json_valid(tags_json));

ALTER TABLE episodes ADD COLUMN chapters_json TEXT NOT NULL DEFAULT '[]' CHECK(json_valid(chapters_json));
ALTER TABLE episodes ADD COLUMN chapters_url TEXT NOT NULL DEFAULT '';

ALTER TABLE uploads ADD COLUMN description TEXT NOT NULL DEFAULT '';
ALTER TABLE uploads ADD COLUMN author TEXT NOT NULL DEFAULT '';
ALTER TABLE uploads ADD COLUMN thumbnail_url TEXT NOT NULL DEFAULT '';
ALTER TABLE uploads ADD COLUMN source_url TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS speaker_mappings (
    source_type        TEXT NOT NULL CHECK(source_type IN('episode','upload')),
    source_id          TEXT NOT NULL,
    transcript_version INTEGER NOT NULL,
    speaker_label      TEXT NOT NULL,
    confirmed_name     TEXT NOT NULL,
    updated_at         TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (source_type, source_id, transcript_version, speaker_label)
);
CREATE INDEX IF NOT EXISTS idx_speaker_mappings_source ON speaker_mappings(source_type, source_id, transcript_version);

CREATE TRIGGER speaker_mappings_episode_purge AFTER DELETE ON episodes BEGIN
  DELETE FROM speaker_mappings WHERE source_type='episode' AND source_id=old.id;
END;
CREATE TRIGGER speaker_mappings_upload_purge AFTER DELETE ON uploads BEGIN
  DELETE FROM speaker_mappings WHERE source_type='upload' AND source_id=old.id;
END;
