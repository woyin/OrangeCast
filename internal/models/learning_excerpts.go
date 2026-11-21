package models

// LearningExcerpt freezes a contiguous transcript window and its original audio.
// Positions remain absolute source seconds, including notes and saved progress.
type LearningExcerpt struct {
	ID           string     `json:"id"`
	SourceType   SourceType `json:"source_type"`
	SourceID     string     `json:"source_id"`
	SnapshotID   string     `json:"snapshot_id"`
	AudioSHA256  string     `json:"audio_sha256"`
	SegmentIDs   []string   `json:"segment_ids"`
	StartSeconds float64    `json:"start_seconds"`
	EndSeconds   float64    `json:"end_seconds"`
	Note         string     `json:"note,omitempty"`
	Tags         []string   `json:"tags,omitempty"`
	CreatedAt    string     `json:"created_at"`
	// SnapshotVersion 是片段冻结时所用转录版本的版本号；只读，用于显示原文身份与回链。
	SnapshotVersion int `json:"snapshot_version,omitempty"`
}

// BoundaryCalibration 记录一次显式的 AI 边界校准建议。
// 建议本身不改变片段区间；只有 Owner 明确采用（AdoptBoundaryCalibration）才改变。
type BoundaryCalibration struct {
	ID                   string   `json:"id"`
	ExcerptID            string   `json:"excerpt_id"`
	Status               string   `json:"status"`
	BaseSegmentIDs       []string `json:"base_segment_ids"`
	BaseStartSeconds     float64  `json:"base_start_seconds"`
	BaseEndSeconds       float64  `json:"base_end_seconds"`
	ProposedSegmentIDs   []string `json:"proposed_segment_ids"`
	ProposedStartSeconds float64  `json:"proposed_start_seconds"`
	ProposedEndSeconds   float64  `json:"proposed_end_seconds"`
	Rationale            string   `json:"rationale,omitempty"`
	Provider             string   `json:"provider"`
	Model                string   `json:"model"`
	InputUnits           int      `json:"input_units"`
	OutputUnits          int      `json:"output_units"`
	// CostCents 为 nil 表示价格未知，不把未知价格显示为免费。
	CostCents *int64 `json:"cost_cents,omitempty"`
	AdoptedAt string `json:"adopted_at,omitempty"`
	CreatedAt string `json:"created_at"`
}
