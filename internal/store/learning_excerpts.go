package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/google/uuid"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"modernc.org/sqlite"
)

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("cwp_snip_note_contains", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		return strings.Contains(strings.ToLower(fmt.Sprint(args[0])), fmt.Sprint(args[1])), nil
	})
	sqlite.MustRegisterDeterministicScalarFunction("cwp_snip_tag_equal", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		return strings.EqualFold(fmt.Sprint(args[0]), fmt.Sprint(args[1])), nil
	})
}

// CreateLearningExcerpt accepts only a contiguous window from an existing,
// immutable audio transcript. It never infers segments or downloads audio.
func (s *Store) CreateLearningExcerpt(ctx context.Context, snapshotID string, segmentIDs []string) (*models.LearningExcerpt, error) {
	if snapshotID == "" || len(snapshotID) > 200 || len(segmentIDs) == 0 || len(segmentIDs) > 100 {
		return nil, ErrInvalidEditorialState
	}
	snap, segments, _, err := s.SnapshotContent(ctx, snapshotID)
	if err != nil {
		return nil, err
	}
	if snap.Kind != models.SnapshotKindAudio || snap.AudioSHA256 == "" {
		return nil, ErrInvalidEditorialState
	}
	start := -1
	for i, seg := range segments {
		if seg.ID == segmentIDs[0] {
			start = i
			break
		}
	}
	if start < 0 || start+len(segmentIDs) > len(segments) {
		return nil, ErrInvalidEditorialState
	}
	seen := map[string]bool{}
	for i, id := range segmentIDs {
		seg := segments[start+i]
		if seen[id] || seg.ID != id || math.IsNaN(seg.Start) || math.IsInf(seg.Start, 0) || math.IsNaN(seg.End) || math.IsInf(seg.End, 0) || seg.Start < 0 || seg.End <= seg.Start {
			return nil, ErrInvalidEditorialState
		}
		seen[id] = true
		if i > 0 && seg.Start < segments[start+i-1].Start {
			return nil, ErrInvalidEditorialState
		}
	}
	excerpt := &models.LearningExcerpt{ID: uuid.NewString(), SourceType: snap.SourceType, SourceID: snap.SourceID, SnapshotID: snapshotID, AudioSHA256: snap.AudioSHA256, SegmentIDs: append([]string(nil), segmentIDs...), StartSeconds: segments[start].Start, EndSeconds: segments[start+len(segmentIDs)-1].End}
	if _, err = s.CheckLearningExcerpt(ctx, excerpt); err != nil {
		return nil, err
	}
	ids, _ := json.Marshal(segmentIDs)
	_, err = s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO learning_excerpts(id,source_type,source_id,snapshot_id,audio_sha256,segment_ids_json,start_seconds,end_seconds)VALUES(?,?,?,?,?,?,?,?)`, excerpt.ID, excerpt.SourceType, excerpt.SourceID, excerpt.SnapshotID, excerpt.AudioSHA256, string(ids), excerpt.StartSeconds, excerpt.EndSeconds)
	if err != nil {
		return nil, err
	}
	var id string
	if err = s.DB.QueryRowContext(ctx, `SELECT id FROM learning_excerpts WHERE snapshot_id=? AND start_seconds=? AND end_seconds=?`, snapshotID, excerpt.StartSeconds, excerpt.EndSeconds).Scan(&id); err != nil {
		return nil, err
	}
	return s.GetLearningExcerpt(ctx, id)
}

// learningExcerptColumns 所有读取共用的列顺序，避免 scan 顺序漂移。
// 冻结版本号随片段一起读出，用于显示原文身份与回链。
const learningExcerptColumns = `e.id,e.source_type,e.source_id,e.snapshot_id,e.audio_sha256,e.segment_ids_json,e.start_seconds,e.end_seconds,COALESCE(e.note,''),COALESCE(e.tags_json,'[]'),e.created_at,COALESCE(s.content_version,0)`

type excerptScanner interface{ Scan(...any) error }

func scanLearningExcerpt(row excerptScanner) (*models.LearningExcerpt, error) {
	e := &models.LearningExcerpt{}
	var ids, tagsJSON string
	if err := row.Scan(&e.ID, &e.SourceType, &e.SourceID, &e.SnapshotID, &e.AudioSHA256, &ids, &e.StartSeconds, &e.EndSeconds, &e.Note, &tagsJSON, &e.CreatedAt, &e.SnapshotVersion); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if err := json.Unmarshal([]byte(ids), &e.SegmentIDs); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(tagsJSON), &e.Tags)
	return e, nil
}

// GetLearningExcerpt returns the immutable interval and its frozen source identity.
func (s *Store) GetLearningExcerpt(ctx context.Context, id string) (*models.LearningExcerpt, error) {
	return scanLearningExcerpt(s.DB.QueryRowContext(ctx, `SELECT `+learningExcerptColumns+` FROM learning_excerpts e LEFT JOIN source_snapshots s ON s.id=e.snapshot_id WHERE e.id=?`, id))
}

// getLearningExcerptTx 在事务内读取片段，供需要原子读改写的调用方使用。
func getLearningExcerptTx(ctx context.Context, tx *sql.Tx, id string) (*models.LearningExcerpt, error) {
	return scanLearningExcerpt(tx.QueryRowContext(ctx, `SELECT `+learningExcerptColumns+` FROM learning_excerpts e LEFT JOIN source_snapshots s ON s.id=e.snapshot_id WHERE e.id=?`, id))
}

// snapshotContentTx 在事务内读取冻结快照内容，语义与 SnapshotContent 相同。
func snapshotContentTx(ctx context.Context, tx *sql.Tx, snapshotID string) (*models.SourceSnapshot, []provider.Segment, []models.DocumentSegment, error) {
	snap, err := sGetSourceSnapshotTx(ctx, tx, snapshotID)
	if err != nil {
		return nil, nil, nil, err
	}
	if snap.Status == models.SnapshotPurged {
		return nil, nil, nil, fmt.Errorf("%w: 来源已彻底删除，快照 %s 失效", ErrSnapshotInvalidated, snap.ID)
	}
	if snap.Kind != models.SnapshotKindAudio {
		return nil, nil, nil, fmt.Errorf("%w: 未知快照类别 %s", ErrInvalidEditorialState, snap.Kind)
	}
	var payloadJSON string
	if err := tx.QueryRowContext(ctx, `SELECT payload FROM artifact_versions WHERE source_type=? AND source_id=? AND kind=? AND version=?`, string(snap.SourceType), snap.SourceID, KindTranscript, snap.ContentVersion).Scan(&payloadJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, nil, fmt.Errorf("%w: 转录版本 %d 不存在", ErrSnapshotInvalidated, snap.ContentVersion)
		}
		return nil, nil, nil, err
	}
	var payload provider.TranscriptPayload
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		return nil, nil, nil, fmt.Errorf("解析快照转录载荷: %w", err)
	}
	return snap, payload.Segments, nil, nil
}

// sGetSourceSnapshotTx 在事务内读取快照元数据。
func sGetSourceSnapshotTx(ctx context.Context, tx *sql.Tx, snapshotID string) (*models.SourceSnapshot, error) {
	return scanSourceSnapshot(tx.QueryRowContext(ctx, `SELECT id, source_type, source_id, kind, title, content_version, content_version_id, audio_sha256, legacy, status, created_at FROM source_snapshots WHERE id=?`, snapshotID))
}

// CheckLearningExcerpt rechecks current source and exact frozen content/audio.
func (s *Store) CheckLearningExcerpt(ctx context.Context, e *models.LearningExcerpt) (*models.LearningExcerpt, error) {
	if e == nil {
		return nil, ErrInvalidEditorialState
	}
	snap, segs, _, err := s.SnapshotContent(ctx, e.SnapshotID)
	if err != nil {
		return nil, err
	}
	if snap.SourceType != e.SourceType || snap.SourceID != e.SourceID || snap.AudioSHA256 != e.AudioSHA256 || snap.Kind != models.SnapshotKindAudio {
		return nil, ErrConflict
	}
	first := -1
	for i, seg := range segs {
		if len(e.SegmentIDs) > 0 && seg.ID == e.SegmentIDs[0] {
			first = i
			break
		}
	}
	if first < 0 || first+len(e.SegmentIDs) > len(segs) {
		return nil, ErrSnapshotInvalidated
	}
	for i, id := range e.SegmentIDs {
		if segs[first+i].ID != id {
			return nil, ErrSnapshotInvalidated
		}
	}
	if segs[first].Start != e.StartSeconds || segs[first+len(e.SegmentIDs)-1].End != e.EndSeconds {
		return nil, ErrSnapshotInvalidated
	}
	item, err := s.CheckListeningIdentity(ctx, models.ListeningQueueItem{SourceType: e.SourceType, SourceID: e.SourceID, Mode: "original", AudioSHA256: e.AudioSHA256})
	if err != nil {
		return nil, err
	}
	if !item.Available {
		return nil, fmt.Errorf("%w: %s", ErrConflict, item.Reason)
	}
	ea, err := s.GetEvidenceAudio(ctx, e.SourceType, e.SourceID)
	if err != nil {
		return nil, err
	}
	if ea.Status != "ready" || ea.SHA256 != e.AudioSHA256 {
		return nil, ErrConflict
	}
	return e, nil
}
func (s *Store) saveLearningExcerptProgress(ctx context.Context, p *models.ListeningProgress, expected int64, cas bool) (*models.ListeningProgress, error) {
	if p.ExcerptID == "" || len(p.ExcerptID) > 200 || p.PlanID != "" || p.PlanVersion != 0 || p.ItemPosition != 0 || p.HighlightID != "" || math.IsNaN(p.ItemOffsetSeconds) || math.IsInf(p.ItemOffsetSeconds, 0) || math.IsNaN(p.Speed) || math.IsInf(p.Speed, 0) || p.Speed < 0.5 || p.Speed > 3 || expected < 0 {
		return nil, ErrInvalidEditorialState
	}
	e, err := s.GetLearningExcerpt(ctx, p.ExcerptID)
	if err != nil {
		return nil, err
	}
	if e.SourceType != p.SourceType || e.SourceID != p.SourceID || p.AudioSHA256 != e.AudioSHA256 || (p.SnapshotID != "" && p.SnapshotID != e.SnapshotID) {
		return nil, ErrConflict
	}
	if p.ItemOffsetSeconds < e.StartSeconds || p.ItemOffsetSeconds > e.EndSeconds {
		return nil, ErrInvalidEditorialState
	}
	if _, err = s.CheckLearningExcerpt(ctx, e); err != nil {
		return nil, err
	}
	if p.ID == "" {
		p.ID = uuid.NewString()
	}
	if p.Seq < 1 {
		p.Seq = 1
	}
	var res sql.Result
	if !cas {
		res, err = s.DB.ExecContext(ctx, `INSERT INTO learning_excerpt_progress(id,excerpt_id,item_offset_seconds,speed,seq)VALUES(?,?,?,?,?) ON CONFLICT(excerpt_id)DO UPDATE SET item_offset_seconds=excluded.item_offset_seconds,speed=excluded.speed,seq=excluded.seq,revision=learning_excerpt_progress.revision+1,updated_at=datetime('now') WHERE excluded.seq>learning_excerpt_progress.seq`, p.ID, p.ExcerptID, p.ItemOffsetSeconds, p.Speed, p.Seq)
	} else if expected == 0 {
		res, err = s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO learning_excerpt_progress(id,excerpt_id,item_offset_seconds,speed,seq)VALUES(?,?,?,?,?)`, p.ID, p.ExcerptID, p.ItemOffsetSeconds, p.Speed, p.Seq)
	} else {
		res, err = s.DB.ExecContext(ctx, `UPDATE learning_excerpt_progress SET item_offset_seconds=?,speed=?,seq=?,revision=revision+1,updated_at=datetime('now')WHERE excerpt_id=? AND revision=?`, p.ItemOffsetSeconds, p.Speed, p.Seq, p.ExcerptID, expected)
	}
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if cas && n == 0 {
		return nil, ErrConflict
	}
	return s.GetLearningExcerptProgress(ctx, p.SourceType, p.SourceID, p.ExcerptID)
}

// GetLearningExcerptProgress returns progress scoped to one excerpt and its source.
func (s *Store) GetLearningExcerptProgress(ctx context.Context, sourceType models.SourceType, sourceID, excerptID string) (*models.ListeningProgress, error) {
	p := &models.ListeningProgress{Mode: "excerpt"}
	err := s.DB.QueryRowContext(ctx, `SELECT p.id,e.source_type,e.source_id,e.id,e.audio_sha256,p.item_offset_seconds,p.speed,p.seq,p.revision,p.updated_at FROM learning_excerpt_progress p JOIN learning_excerpts e ON e.id=p.excerpt_id WHERE e.id=? AND e.source_type=? AND e.source_id=?`, excerptID, sourceType, sourceID).Scan(&p.ID, &p.SourceType, &p.SourceID, &p.ExcerptID, &p.AudioSHA256, &p.ItemOffsetSeconds, &p.Speed, &p.Seq, &p.Revision, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	e, err := s.GetLearningExcerpt(ctx, excerptID)
	if err != nil {
		return nil, err
	}
	snap, err := s.GetSourceSnapshot(ctx, e.SnapshotID)
	if err != nil {
		return nil, err
	}
	p.SnapshotVersion = snap.ContentVersion
	p.SnapshotID = e.SnapshotID
	p.SegmentIDs = e.SegmentIDs
	p.StartSeconds = e.StartSeconds
	p.EndSeconds = e.EndSeconds
	return p, nil
}

// ExcerptListing 是片段列表的一行：冻结区间加所属来源的标题。
type ExcerptListing struct {
	models.LearningExcerpt
	SourceTitle string
}

// ListLearningExcerpts 按创建时间倒序列出已保存的片段（Snip）。
func (s *Store) ListLearningExcerpts(ctx context.Context, limit int) ([]ExcerptListing, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	return s.listLearningExcerpts(ctx, "", nil, limit, 0)
}

// SearchLearningExcerpts matches the whole library before applying pagination.
func (s *Store) SearchLearningExcerpts(ctx context.Context, tag, note string, limit, offset int) ([]ExcerptListing, error) {
	var filters []string
	var args []any
	if tag != "" {
		filters = append(filters, `EXISTS (SELECT 1 FROM json_each(e.tags_json) t WHERE t.type='text' AND cwp_snip_tag_equal(t.value,?))`)
		args = append(args, tag)
	}
	if note != "" {
		filters = append(filters, `cwp_snip_note_contains(e.note,?)`)
		args = append(args, strings.ToLower(note))
	}
	return s.listLearningExcerpts(ctx, strings.Join(filters, " AND "), args, limit, offset)
}

// LearningExcerptTags returns tag choices across all saved excerpts.
func (s *Store) LearningExcerptTags(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT t.value FROM learning_excerpts e, json_each(e.tags_json) t WHERE t.type='text' AND t.value!='' ORDER BY t.value`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tags []string
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, err
		}
		tags = append(tags, tag)
	}
	return tags, rows.Err()
}

// LearningExcerptListing loads a specific excerpt for an edit retry.
func (s *Store) LearningExcerptListing(ctx context.Context, id string) ([]ExcerptListing, error) {
	return s.listLearningExcerpts(ctx, "e.id=?", []any{id}, 1, 0)
}

func (s *Store) listLearningExcerpts(ctx context.Context, filter string, args []any, limit, offset int) ([]ExcerptListing, error) {
	if filter != "" {
		filter = " WHERE " + filter
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+learningExcerptColumns+`,
 COALESCE(CASE e.source_type WHEN 'episode' THEN ep.title ELSE up.original_filename END,'')
 FROM learning_excerpts e
 LEFT JOIN source_snapshots s ON s.id=e.snapshot_id
 LEFT JOIN episodes ep ON e.source_type='episode' AND ep.id=e.source_id
 LEFT JOIN uploads up ON e.source_type='upload' AND up.id=e.source_id
 `+filter+` ORDER BY e.created_at DESC, e.rowid DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExcerptListing
	for rows.Next() {
		var l ExcerptListing
		var ids, tagsJSON string
		if err := rows.Scan(&l.ID, &l.SourceType, &l.SourceID, &l.SnapshotID, &l.AudioSHA256, &ids, &l.StartSeconds, &l.EndSeconds, &l.Note, &tagsJSON, &l.CreatedAt, &l.SnapshotVersion, &l.SourceTitle); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(ids), &l.SegmentIDs); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(tagsJSON), &l.Tags)
		out = append(out, l)
	}
	return out, rows.Err()
}

// ListLearningExcerptsForSource 按区间起始时间升序列出某来源已保存的片段（Snip）。
func (s *Store) ListLearningExcerptsForSource(ctx context.Context, sourceType models.SourceType, sourceID string) ([]models.LearningExcerpt, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+learningExcerptColumns+` FROM learning_excerpts e LEFT JOIN source_snapshots s ON s.id=e.snapshot_id WHERE e.source_type=? AND e.source_id=? ORDER BY e.start_seconds ASC, e.created_at ASC`, sourceType, sourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.LearningExcerpt
	for rows.Next() {
		e, err := scanLearningExcerpt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

// DeleteLearningExcerpt 删除一条已保存的片段，并清理其播放进度与队列引用。
func (s *Store) DeleteLearningExcerpt(ctx context.Context, id string) error {
	if id == "" {
		return ErrInvalidEditorialState
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM learning_excerpt_progress WHERE excerpt_id=?`, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE listening_queue_state SET current_item_id='',revision=revision+1 WHERE current_item_id IN(SELECT id FROM listening_queue_entries WHERE excerpt_id=?)`, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM listening_queue_entries WHERE excerpt_id=?`, id); err != nil {
		return err
	}
	// 片段删除后，它自己那条"加入每日回顾"的本地批次不再有可用依据：
	// 删除批次（题目随 ON DELETE CASCADE 一并删除）会带走对应的安排与作答记录。
	// 只删本地入榜批次，不碰每周生成的批次，也不碰其他片段的批次。
	if _, err = tx.ExecContext(ctx, `DELETE FROM learning_review_batches WHERE week_key=?`, "enrolled:snip:"+id); err != nil {
		return err
	}
	// 仍指向本片段的回顾批次（如每周生成里选用了它）保留，但明确标记依据不可用。
	res, err := tx.ExecContext(ctx, `DELETE FROM learning_excerpts WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// UpdateLearningExcerptMeta 更新片段的个人备注与标签（不改动冻结的原文区间）。
func (s *Store) UpdateLearningExcerptMeta(ctx context.Context, id, note string, tags []string) (*models.LearningExcerpt, error) {
	if id == "" || len(note) > 4000 || len(tags) > 20 {
		return nil, ErrInvalidEditorialState
	}
	var cleanedTags []string
	seen := map[string]bool{}
	for _, tag := range tags {
		if len(tag) > 60 {
			return nil, ErrInvalidEditorialState
		}
		if tag != "" && !seen[tag] {
			seen[tag] = true
			cleanedTags = append(cleanedTags, tag)
		}
	}
	if cleanedTags == nil {
		cleanedTags = []string{}
	}
	tagsBytes, _ := json.Marshal(cleanedTags)
	res, err := s.DB.ExecContext(ctx, `UPDATE learning_excerpts SET note=?,tags_json=? WHERE id=?`, note, string(tagsBytes), id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetLearningExcerpt(ctx, id)
}

// excerptWindowFromSegments 在快照 Segment 序列中定位片段的连续窗口。
// 返回窗口的首尾下标；片段与当前快照不再一致时返回 ErrSnapshotInvalidated。
func excerptWindowFromSegments(segmentIDs []string, segs []provider.Segment) (int, int, error) {
	if len(segmentIDs) == 0 || len(segs) == 0 {
		return 0, 0, ErrSnapshotInvalidated
	}
	first := -1
	for i, seg := range segs {
		if seg.ID == segmentIDs[0] {
			first = i
			break
		}
	}
	if first < 0 || first+len(segmentIDs) > len(segs) {
		return 0, 0, ErrSnapshotInvalidated
	}
	for i, id := range segmentIDs {
		if segs[first+i].ID != id {
			return 0, 0, ErrSnapshotInvalidated
		}
	}
	return first, first + len(segmentIDs) - 1, nil
}

// AdjustLearningExcerptWindow 沿同一来源快照中的相邻 Segment 微调片段首尾边界。
// action 支持 expand_start、shrink_start、expand_end、shrink_end。
// 读取、校验与写入在同一事务内完成：并发点击不会用旧窗口覆盖新窗口，
// 写入失败时窗口与进度都保持原值。
func (s *Store) AdjustLearningExcerptWindow(ctx context.Context, id, action string) (*models.LearningExcerpt, error) {
	if strings.TrimSpace(id) == "" {
		return nil, ErrInvalidEditorialState
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	e, err := getLearningExcerptTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	snap, segs, _, err := snapshotContentTx(ctx, tx, e.SnapshotID)
	if err != nil {
		return nil, err
	}
	if snap.SourceType != e.SourceType || snap.SourceID != e.SourceID || snap.AudioSHA256 != e.AudioSHA256 || snap.Kind != models.SnapshotKindAudio {
		return nil, ErrConflict
	}
	first, last, err := excerptWindowFromSegments(e.SegmentIDs, segs)
	if err != nil {
		return nil, err
	}
	switch action {
	case "expand_start":
		if first > 0 {
			first--
		}
	case "shrink_start":
		if first < last {
			first++
		}
	case "expand_end":
		if last < len(segs)-1 {
			last++
		}
	case "shrink_end":
		if last > first {
			last--
		}
	default:
		return nil, ErrInvalidEditorialState
	}
	if last-first+1 > 100 {
		return nil, ErrInvalidEditorialState
	}
	newIDs := make([]string, 0, last-first+1)
	for i := first; i <= last; i++ {
		newIDs = append(newIDs, segs[i].ID)
	}
	newStart := segs[first].Start
	newEnd := segs[last].End
	if newEnd <= newStart {
		return nil, ErrInvalidEditorialState
	}
	idsJSON, _ := json.Marshal(newIDs)
	if _, err = tx.ExecContext(ctx, `UPDATE learning_excerpts SET segment_ids_json=?,start_seconds=?,end_seconds=? WHERE id=?`, string(idsJSON), newStart, newEnd, id); err != nil {
		if isUniqueConstraintErr(err) {
			return nil, ErrConflict
		}
		return nil, err
	}
	// 区间变化后把进度夹回新区间，避免续听位置落到窗口之外。
	if _, err = tx.ExecContext(ctx, `UPDATE learning_excerpt_progress SET item_offset_seconds=MIN(MAX(item_offset_seconds,?),?) WHERE excerpt_id=?`, newStart, newEnd, id); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetLearningExcerpt(ctx, id)
}
