-- 0096 Snip 边界校准审计：AI 建议与 Owner 采用分离记录。
-- 建议本身不改变片段区间；只有 Owner 明确采用（status='adopted'）时，
-- 才在同一事务里把 learning_excerpts 的区间改为建议值。
CREATE TABLE IF NOT EXISTS learning_excerpt_boundary_calibrations (
    id                      TEXT PRIMARY KEY,
    excerpt_id              TEXT NOT NULL REFERENCES learning_excerpts(id) ON DELETE CASCADE,
    status                  TEXT NOT NULL DEFAULT 'proposed'
                            CHECK(status IN('proposed','adopted','dismissed')),
    base_segment_ids_json   TEXT NOT NULL CHECK(json_valid(base_segment_ids_json)),
    base_start_seconds      REAL NOT NULL,
    base_end_seconds        REAL NOT NULL,
    proposed_segment_ids_json TEXT NOT NULL CHECK(json_valid(proposed_segment_ids_json)),
    proposed_start_seconds  REAL NOT NULL,
    proposed_end_seconds    REAL NOT NULL CHECK(proposed_end_seconds>proposed_start_seconds),
    rationale               TEXT NOT NULL DEFAULT '',
    provider                TEXT NOT NULL,
    model                   TEXT NOT NULL,
    input_units             INTEGER NOT NULL DEFAULT 0,
    output_units            INTEGER NOT NULL DEFAULT 0,
    cost_cents              INTEGER,
    adopted_at              TEXT NOT NULL DEFAULT '',
    created_at              TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX IF NOT EXISTS idx_excerpt_boundary_calibrations_excerpt
    ON learning_excerpt_boundary_calibrations(excerpt_id, created_at DESC);
-- 同一片段在同一基础区间上只保留一条待采用建议，避免重复点击产生重复条目。
CREATE UNIQUE INDEX IF NOT EXISTS one_proposed_boundary_calibration
    ON learning_excerpt_boundary_calibrations(excerpt_id, base_segment_ids_json)
    WHERE status='proposed';
