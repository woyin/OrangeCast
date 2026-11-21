package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
)

// UpsertSpeakerMapping 保存或删除（当 confirmedName 为空时）经 Owner 确认的说话人实名映射。
// 保存前必须校验：来源存在、转录版本存在且属于该来源、speakerLabel 是该版本里真实出现的标签。
// 这样页面表单无法为不存在的说话人写入姓名，也不会把映射挂到别的转录版本上。
func (s *Store) UpsertSpeakerMapping(ctx context.Context, sourceType models.SourceType, sourceID string, transcriptVersion int, speakerLabel, confirmedName string) error {
	if (sourceType != models.SourceEpisode && sourceType != models.SourceUpload) || strings.TrimSpace(sourceID) == "" || transcriptVersion < 1 {
		return ErrInvalidEditorialState
	}
	speakerLabel = strings.TrimSpace(speakerLabel)
	confirmedName = strings.TrimSpace(confirmedName)
	if speakerLabel == "" || len(speakerLabel) > 120 || len(confirmedName) > 120 {
		return ErrInvalidEditorialState
	}
	labels, err := s.transcriptSpeakerLabels(ctx, sourceType, sourceID, transcriptVersion)
	if err != nil {
		return err
	}
	if !labels[speakerLabel] {
		return fmt.Errorf("%w: 转录版本 %d 中没有说话人标签 %q", ErrInvalidEditorialState, transcriptVersion, speakerLabel)
	}
	if confirmedName == "" {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM speaker_mappings WHERE source_type=? AND source_id=? AND transcript_version=? AND speaker_label=?`,
			sourceType, sourceID, transcriptVersion, speakerLabel)
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO speaker_mappings(source_type,source_id,transcript_version,speaker_label,confirmed_name,updated_at)
		VALUES(?,?,?,?,?,datetime('now'))
		ON CONFLICT(source_type,source_id,transcript_version,speaker_label)
		DO UPDATE SET confirmed_name=excluded.confirmed_name,updated_at=datetime('now')`,
		sourceType, sourceID, transcriptVersion, speakerLabel, confirmedName)
	return err
}

// transcriptSpeakerLabels 读取指定来源与转录版本里实际出现的说话人标签集合。
// 只读该版本的不可变载荷；版本不存在或不属于该来源时返回 ErrNotFound。
func (s *Store) transcriptSpeakerLabels(ctx context.Context, sourceType models.SourceType, sourceID string, transcriptVersion int) (map[string]bool, error) {
	var payload string
	err := s.DB.QueryRowContext(ctx,
		`SELECT payload FROM artifact_versions WHERE source_type=? AND source_id=? AND kind=? AND version=?`,
		string(sourceType), sourceID, string(KindTranscript), transcriptVersion).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: 转录版本 %d 不存在", ErrNotFound, transcriptVersion)
	}
	if err != nil {
		return nil, err
	}
	var doc struct {
		Segments []provider.Segment `json:"segments"`
	}
	if err := json.Unmarshal([]byte(payload), &doc); err != nil {
		return nil, fmt.Errorf("解析转录载荷: %w", err)
	}
	labels := map[string]bool{}
	for _, seg := range doc.Segments {
		if label := strings.TrimSpace(seg.Speaker); label != "" {
			labels[label] = true
		}
	}
	return labels, nil
}

// ListSpeakerMappings 返回某来源指定转录版本的说话人映射（speaker_label -> confirmed_name）。
func (s *Store) ListSpeakerMappings(ctx context.Context, sourceType models.SourceType, sourceID string, transcriptVersion int) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT speaker_label,confirmed_name FROM speaker_mappings WHERE source_type=? AND source_id=? AND transcript_version=? ORDER BY speaker_label`,
		sourceType, sourceID, transcriptVersion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var label, name string
		if err := rows.Scan(&label, &name); err != nil {
			return nil, err
		}
		out[label] = name
	}
	return out, rows.Err()
}
