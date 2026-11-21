package store

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/woyin/orangecast/internal/models"
)

func TestSnipLifecycleSpeakerMappingAndReviewEnroll(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	ep, snap := seedLearningExcerpt(t, s)

	ex, err := s.CreateLearningExcerpt(ctx, snap, []string{"b"})
	if err != nil {
		t.Fatalf("CreateLearningExcerpt: %v", err)
	}

	// 微调边界：向前扩展 -> 向后扩展 -> 收缩开头 -> 收缩结尾
	ex, err = s.AdjustLearningExcerptWindow(ctx, ex.ID, "expand_start")
	if err != nil || len(ex.SegmentIDs) != 2 || ex.SegmentIDs[0] != "a" {
		t.Fatalf("expand_start: %+v %v", ex, err)
	}
	ex, err = s.AdjustLearningExcerptWindow(ctx, ex.ID, "expand_end")
	if err != nil || len(ex.SegmentIDs) != 3 || ex.SegmentIDs[2] != "c" {
		t.Fatalf("expand_end: %+v %v", ex, err)
	}
	ex, err = s.AdjustLearningExcerptWindow(ctx, ex.ID, "shrink_start")
	if err != nil || len(ex.SegmentIDs) != 2 || ex.SegmentIDs[0] != "b" {
		t.Fatalf("shrink_start: %+v %v", ex, err)
	}
	ex, err = s.AdjustLearningExcerptWindow(ctx, ex.ID, "shrink_end")
	if err != nil || len(ex.SegmentIDs) != 1 || ex.SegmentIDs[0] != "b" {
		t.Fatalf("shrink_end: %+v %v", ex, err)
	}

	// 更新备注与标签
	ex, err = s.UpdateLearningExcerptMeta(ctx, ex.ID, "关键灵感备注", []string{"架构", "架构", "认知"})
	if err != nil || ex.Note != "关键灵感备注" || len(ex.Tags) != 2 {
		t.Fatalf("UpdateLearningExcerptMeta: %+v %v", ex, err)
	}

	listBySrc, err := s.ListLearningExcerptsForSource(ctx, models.SourceEpisode, ep)
	if err != nil || len(listBySrc) != 1 {
		t.Fatalf("ListLearningExcerptsForSource: %+v %v", listBySrc, err)
	}

	// 将 Snip 加入每日回顾并启动短会话
	now := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	itemID, err := s.EnrollExcerptInReview(ctx, ex.ID, now)
	if err != nil || itemID == "" {
		t.Fatalf("EnrollExcerptInReview: %v", err)
	}
	itemID2, err := s.EnrollExcerptInReview(ctx, ex.ID, now)
	if err != nil || itemID2 != itemID {
		t.Fatalf("EnrollExcerptInReview idempotent: %s vs %s (%v)", itemID2, itemID, err)
	}
	due, err := s.DueReviewCount(ctx, now)
	if err != nil || due != 1 {
		t.Fatalf("DueReviewCount want 1, got %d (%v)", due, err)
	}
	sess, err := s.StartReviewSession(ctx, uuid.NewString(), 3, now)
	if err != nil || sess == nil {
		t.Fatalf("StartReviewSession: %v", err)
	}

	// 指数级间隔：streak 2->30, 3->60, 4->120
	for _, tc := range []struct {
		prev, wantDays, wantStreak int
	}{{2, 30, 3}, {3, 60, 4}, {4, 120, 5}} {
		dueAt, st, err := NextReviewDue(now, "UTC", "explain", tc.prev)
		if err != nil || st != tc.wantStreak || !dueAt.Equal(now.AddDate(0, 0, tc.wantDays)) {
			t.Fatalf("NextReviewDue(%d): got (%v, %d, %v)", tc.prev, dueAt, st, err)
		}
	}

	// 说话人映射：先让该转录版本真实带有说话人标签（映射只接受版本内真实出现的标签）。
	if _, err := s.DB.ExecContext(ctx, `UPDATE artifact_versions SET payload=?
		WHERE source_type='episode' AND source_id=? AND kind='transcript' AND version=1`,
		`{"segments":[{"id":"a","start":20,"end":30,"text":"甲","speaker":"SPEAKER_00"},{"id":"b","start":30,"end":40,"text":"乙","speaker":"SPEAKER_00"},{"id":"c","start":40,"end":50,"text":"丙","speaker":"SPEAKER_01"}]}`, ep); err != nil {
		t.Fatal(err)
	}
	// 不存在于该版本的标签必须被拒绝，不能把姓名挂到虚构说话人上。
	if err := s.UpsertSpeakerMapping(ctx, models.SourceEpisode, ep, 1, "SPEAKER_99", "某人"); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("虚构标签应被拒绝，got %v", err)
	}
	// 不存在的转录版本同样必须拒绝。
	if err := s.UpsertSpeakerMapping(ctx, models.SourceEpisode, ep, 7, "SPEAKER_00", "某人"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在的转录版本应返回 ErrNotFound，got %v", err)
	}
	if err := s.UpsertSpeakerMapping(ctx, models.SourceEpisode, ep, 1, "SPEAKER_00", "张潇雨"); err != nil {
		t.Fatalf("UpsertSpeakerMapping: %v", err)
	}
	sm, err := s.ListSpeakerMappings(ctx, models.SourceEpisode, ep, 1)
	if err != nil || sm["SPEAKER_00"] != "张潇雨" {
		t.Fatalf("ListSpeakerMappings: %+v %v", sm, err)
	}
	if err := s.UpsertSpeakerMapping(ctx, models.SourceEpisode, ep, 1, "SPEAKER_00", ""); err != nil {
		t.Fatalf("Delete SpeakerMapping: %v", err)
	}
	sm, _ = s.ListSpeakerMappings(ctx, models.SourceEpisode, ep, 1)
	if len(sm) != 0 {
		t.Fatalf("期望映射已删除: %+v", sm)
	}

	// 说话人分离缺失时不得推断姓名：没有 speaker 字段的转录版本不允许写入实名映射。
	if _, err := s.DB.ExecContext(ctx, `UPDATE artifact_versions SET payload=?
		WHERE source_type='episode' AND source_id=? AND kind='transcript' AND version=1`,
		`{"segments":[{"id":"a","start":20,"end":30,"text":"甲"}]}`, ep); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertSpeakerMapping(ctx, models.SourceEpisode, ep, 1, "SPEAKER_00", "猜测姓名"); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("无说话人标签时不应接受实名映射，got %v", err)
	}

	// Upload 元数据与预热空状态
	up, err := s.CreateUpload(ctx, "talk.mp3", "audio/mpeg", 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateUploadMeta(ctx, up.ID, "原始节目说明", "https://www.xiaoyuzhoufm.com/episode/1"); err != nil {
		t.Fatalf("UpdateUploadMeta: %v", err)
	}
	gotUp, err := s.GetUploadByID(ctx, up.ID)
	if err != nil || gotUp.Description != "原始节目说明" || gotUp.SourceURL != "https://www.xiaoyuzhoufm.com/episode/1" {
		t.Fatalf("GetUploadByID meta: %+v %v", gotUp, err)
	}
	if err := s.PrewarmKnowledgeEmbeddingMatrix(ctx); err != nil {
		t.Fatalf("PrewarmKnowledgeEmbeddingMatrix empty: %v", err)
	}

	// 删除片段后，每日回顾自动标记不可用且片段消失
	if err := s.DeleteLearningExcerpt(ctx, ex.ID); err != nil {
		t.Fatalf("DeleteLearningExcerpt: %v", err)
	}
	if _, err := s.GetLearningExcerpt(ctx, ex.ID); err != ErrNotFound {
		t.Fatalf("期望片段已删除，got %v", err)
	}
}
