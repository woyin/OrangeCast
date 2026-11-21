// learning_excerpts_boundary.go Snip 边界校准（可选显式动作）。
//
// 边界校准是"建议"与"采用"两段式：AI 只对真实候选 Segment 给出建议区间，
// 建议本身不改变片段；只有 Owner 明确采用时才改变区间。这样一次模型判断
// 不会静默改写 Owner 已冻结的原音区间。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/google/uuid"
	"github.com/woyin/orangecast/internal/models"
)

// BoundaryCalibrationCommand 是一次显式 AI 边界校准建议的输入。
// ProposedSegmentIDs 必须是同一冻结快照中的真实连续 Segment；
// 本命令只记录建议，绝不改动 learning_excerpts。
type BoundaryCalibrationCommand struct {
	ExcerptID        string
	ProposedSegments []string
	Rationale        string
	Provider         string
	Model            string
	InputUnits       int
	OutputUnits      int
	// CostCents 为 nil 表示价格未知；未知价格不记为免费。
	CostCents *int64
}

// boundaryCalibrationColumns 所有读取共用的列顺序。
const boundaryCalibrationColumns = `id,excerpt_id,status,base_segment_ids_json,base_start_seconds,base_end_seconds,
 proposed_segment_ids_json,proposed_start_seconds,proposed_end_seconds,rationale,provider,model,
 input_units,output_units,cost_cents,adopted_at,created_at`

func scanBoundaryCalibration(row interface{ Scan(...any) error }) (*models.BoundaryCalibration, error) {
	c := &models.BoundaryCalibration{}
	var baseIDs, proposedIDs string
	var cost sql.NullInt64
	err := row.Scan(&c.ID, &c.ExcerptID, &c.Status, &baseIDs, &c.BaseStartSeconds, &c.BaseEndSeconds,
		&proposedIDs, &c.ProposedStartSeconds, &c.ProposedEndSeconds, &c.Rationale, &c.Provider, &c.Model,
		&c.InputUnits, &c.OutputUnits, &cost, &c.AdoptedAt, &c.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal([]byte(baseIDs), &c.BaseSegmentIDs); err != nil {
		return nil, err
	}
	if err = json.Unmarshal([]byte(proposedIDs), &c.ProposedSegmentIDs); err != nil {
		return nil, err
	}
	if cost.Valid {
		value := cost.Int64
		c.CostCents = &value
	}
	return c, nil
}

// CreateBoundaryCalibration 记录一次显式 AI 边界校准建议，不改变片段区间。
// 同一片段在同一基础区间上重复建议返回已有建议，不产生重复条目。
func (s *Store) CreateBoundaryCalibration(ctx context.Context, cmd BoundaryCalibrationCommand) (*models.BoundaryCalibration, error) {
	if strings.TrimSpace(cmd.ExcerptID) == "" || len(cmd.ProposedSegments) == 0 || len(cmd.ProposedSegments) > 100 {
		return nil, ErrInvalidEditorialState
	}
	if strings.TrimSpace(cmd.Provider) == "" || strings.TrimSpace(cmd.Model) == "" || cmd.InputUnits < 0 || cmd.OutputUnits < 0 {
		return nil, ErrInvalidEditorialState
	}
	if cmd.CostCents != nil && *cmd.CostCents < 0 {
		return nil, ErrInvalidEditorialState
	}
	e, err := s.GetLearningExcerpt(ctx, cmd.ExcerptID)
	if err != nil {
		return nil, err
	}
	// 来源撤回后不得继续生成建议：区间所依赖的冻结原音必须先仍有效。
	if _, err = s.CheckLearningExcerpt(ctx, e); err != nil {
		return nil, err
	}
	_, segs, _, err := s.SnapshotContent(ctx, e.SnapshotID)
	if err != nil {
		return nil, err
	}
	first, last, err := excerptWindowFromSegments(cmd.ProposedSegments, segs)
	if err != nil {
		return nil, ErrInvalidEditorialState
	}
	baseFirst, baseLast, err := excerptWindowFromSegments(e.SegmentIDs, segs)
	if err != nil {
		return nil, err
	}
	// 建议必须与现有区间有交集：完全无关的窗口不是"校准"，是另一条片段。
	if last < baseFirst || first > baseLast {
		return nil, fmt.Errorf("%w: 建议区间与现有片段不相交", ErrInvalidEditorialState)
	}
	proposedStart, proposedEnd := segs[first].Start, segs[last].End
	if math.IsNaN(proposedStart) || math.IsInf(proposedStart, 0) || proposedEnd <= proposedStart {
		return nil, ErrInvalidEditorialState
	}
	if proposedStart == e.StartSeconds && proposedEnd == e.EndSeconds {
		return nil, fmt.Errorf("%w: 建议区间与现有区间相同，无需校准", ErrInvalidEditorialState)
	}
	baseIDsJSON, _ := json.Marshal(e.SegmentIDs)
	proposedIDsJSON, _ := json.Marshal(cmd.ProposedSegments)
	var cost any
	if cmd.CostCents != nil {
		cost = *cmd.CostCents
	}
	id := uuid.NewString()
	_, err = s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO learning_excerpt_boundary_calibrations(
		id,excerpt_id,status,base_segment_ids_json,base_start_seconds,base_end_seconds,
		proposed_segment_ids_json,proposed_start_seconds,proposed_end_seconds,rationale,provider,model,
		input_units,output_units,cost_cents)VALUES(?,?,'proposed',?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, e.ID, string(baseIDsJSON), e.StartSeconds, e.EndSeconds,
		string(proposedIDsJSON), proposedStart, proposedEnd, strings.TrimSpace(cmd.Rationale),
		strings.TrimSpace(cmd.Provider), strings.TrimSpace(cmd.Model), cmd.InputUnits, cmd.OutputUnits, cost)
	if err != nil {
		return nil, err
	}
	// 并发或重复建议命中唯一索引时返回已有建议。
	return scanBoundaryCalibration(s.DB.QueryRowContext(ctx, `SELECT `+boundaryCalibrationColumns+`
		FROM learning_excerpt_boundary_calibrations WHERE excerpt_id=? AND base_segment_ids_json=? AND status='proposed'`,
		e.ID, string(baseIDsJSON)))
}

// GetBoundaryCalibration 读取一条建议（含历史与已采用记录）。
func (s *Store) GetBoundaryCalibration(ctx context.Context, id string) (*models.BoundaryCalibration, error) {
	return scanBoundaryCalibration(s.DB.QueryRowContext(ctx, `SELECT `+boundaryCalibrationColumns+` FROM learning_excerpt_boundary_calibrations WHERE id=?`, id))
}

// ListBoundaryCalibrations 按时间倒序列出某片段的建议，供页面显示原文与回链。
func (s *Store) ListBoundaryCalibrations(ctx context.Context, excerptID string, limit int) ([]models.BoundaryCalibration, error) {
	if strings.TrimSpace(excerptID) == "" {
		return nil, ErrInvalidEditorialState
	}
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+boundaryCalibrationColumns+`
		FROM learning_excerpt_boundary_calibrations WHERE excerpt_id=? ORDER BY created_at DESC, rowid DESC LIMIT ?`, excerptID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.BoundaryCalibration
	for rows.Next() {
		c, err := scanBoundaryCalibration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// AdoptBoundaryCalibration 由 Owner 明确采用一条建议：在同一事务内校验基础区间
// 仍与片段一致、建议区间仍落在同一冻结快照的连续 Segment 上，然后改写区间并把
// 续听进度夹回新区间。校验失败返回 ErrConflict，片段与进度保持原值。
func (s *Store) AdoptBoundaryCalibration(ctx context.Context, id string) (*models.LearningExcerpt, error) {
	if strings.TrimSpace(id) == "" {
		return nil, ErrInvalidEditorialState
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	cal, err := scanBoundaryCalibration(tx.QueryRowContext(ctx, `SELECT `+boundaryCalibrationColumns+` FROM learning_excerpt_boundary_calibrations WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	if cal.Status != "proposed" {
		return nil, fmt.Errorf("%w: 该建议已处理", ErrConflict)
	}
	e, err := getLearningExcerptTx(ctx, tx, cal.ExcerptID)
	if err != nil {
		return nil, err
	}
	if e.StartSeconds != cal.BaseStartSeconds || e.EndSeconds != cal.BaseEndSeconds || !sameSegments(e.SegmentIDs, cal.BaseSegmentIDs) {
		return nil, fmt.Errorf("%w: 片段区间已变化，请重新生成校准建议", ErrConflict)
	}
	snap, segs, _, err := snapshotContentTx(ctx, tx, e.SnapshotID)
	if err != nil {
		return nil, err
	}
	if snap.SourceType != e.SourceType || snap.SourceID != e.SourceID || snap.AudioSHA256 != e.AudioSHA256 || snap.Kind != models.SnapshotKindAudio {
		return nil, ErrConflict
	}
	// 来源撤回后不可继续采用：冻结原音必须仍是当前可用的证据音频。
	var audioSHA, audioStatus string
	if err = tx.QueryRowContext(ctx, `SELECT sha256,status FROM evidence_audio WHERE source_type=? AND source_id=?`, string(e.SourceType), e.SourceID).Scan(&audioSHA, &audioStatus); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: 来源原音已不可用", ErrConflict)
		}
		return nil, err
	}
	if audioStatus != "ready" || audioSHA != e.AudioSHA256 {
		return nil, fmt.Errorf("%w: 来源原音已变更，原片段不可继续采用", ErrConflict)
	}
	first, last, err := excerptWindowFromSegments(cal.ProposedSegmentIDs, segs)
	if err != nil {
		return nil, fmt.Errorf("%w: 建议区间已失效", ErrConflict)
	}
	newStart, newEnd := segs[first].Start, segs[last].End
	if newEnd <= newStart || newEnd != cal.ProposedEndSeconds || newStart != cal.ProposedStartSeconds {
		return nil, fmt.Errorf("%w: 建议区间与冻结快照不一致", ErrConflict)
	}
	idsJSON, _ := json.Marshal(cal.ProposedSegmentIDs)
	if _, err = tx.ExecContext(ctx, `UPDATE learning_excerpts SET segment_ids_json=?,start_seconds=?,end_seconds=? WHERE id=?`, string(idsJSON), newStart, newEnd, e.ID); err != nil {
		if isUniqueConstraintErr(err) {
			return nil, ErrConflict
		}
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE learning_excerpt_progress SET item_offset_seconds=MIN(MAX(item_offset_seconds,?),?) WHERE excerpt_id=?`, newStart, newEnd, e.ID); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE learning_excerpt_boundary_calibrations SET status='adopted',adopted_at=datetime('now') WHERE id=?`, id); err != nil {
		return nil, err
	}
	// 其余待采用建议基于旧区间，采用后一并作废，避免误用。
	if _, err = tx.ExecContext(ctx, `UPDATE learning_excerpt_boundary_calibrations SET status='dismissed' WHERE excerpt_id=? AND status='proposed'`, e.ID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetLearningExcerpt(ctx, e.ID)
}

// DismissBoundaryCalibration 由 Owner 丢弃一条建议，不改动片段。
func (s *Store) DismissBoundaryCalibration(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE learning_excerpt_boundary_calibrations SET status='dismissed' WHERE id=? AND status='proposed'`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func sameSegments(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
