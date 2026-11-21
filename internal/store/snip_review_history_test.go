package store

import (
	"testing"
	"time"

	"github.com/woyin/orangecast/internal/models"
)

// TestReviewEvidenceRejectsWithdrawnExcerptAudio 证明片段作为每日回顾依据时，
// 来源原音被替换后不再可用：到期计数不把它算进来，提交也会被拒绝。
func TestReviewEvidenceRejectsWithdrawnExcerptAudio(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	ep, snap := seedLearningExcerpt(t, s)
	ex, err := s.CreateLearningExcerpt(ctx, snap, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	itemID, err := s.EnrollExcerptInReview(ctx, ex.ID, now)
	if err != nil || itemID == "" {
		t.Fatalf("入榜: %v", err)
	}
	due, err := s.DueReviewCount(ctx, now)
	if err != nil || due != 1 {
		t.Fatalf("到期数 want 1, got %d (%v)", due, err)
	}

	// 来源原音被替换：片段不再能作为当前有效依据。
	if err := s.UpsertEvidenceAudio(ctx, models.SourceEpisode, ep, "new.mp3", "mp3", 100, "replaced"); err != nil {
		t.Fatal(err)
	}
	due, err = s.DueReviewCount(ctx, now)
	if err != nil || due != 0 {
		t.Fatalf("原音变更后到期数应为 0, got %d (%v)", due, err)
	}
	if _, err := s.StartReviewSession(ctx, "22222222-2222-4222-8222-222222222222", 3, now); err != ErrNotFound {
		t.Fatalf("原音变更后不应能开始会话, got %v", err)
	}
	// 历史仍可读：安排与题目都还在，只是标记为不可用。
	schedules, err := s.ListReviewSchedules(ctx, "", 0)
	if err != nil || len(schedules) != 1 || schedules[0].Available {
		t.Fatalf("历史应保留但标记不可用: %+v (%v)", schedules, err)
	}
	if schedules[0].Warning == "" {
		t.Fatal("不可用时应给出可见原因")
	}
}

// TestReviewIntervalsStayVersionedAndHistoricalDueKept 证明日历间隔阶梯为
// 7/14/30/60/120，规则版本写回安排，旧提醒保持原到期时间不被重算。
func TestReviewIntervalsStayVersionedAndHistoricalDueKept(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ streak, days int }{{0, 7}, {1, 14}, {2, 30}, {3, 60}, {4, 120}, {9, 120}} {
		due, streak, err := NextReviewDue(now, "UTC", "explain", tc.streak)
		if err != nil || streak != tc.streak+1 || !due.Equal(now.AddDate(0, 0, tc.days)) {
			t.Fatalf("阶梯 %d 天不符: %v %d %v", tc.days, due, streak, err)
		}
	}
	// 旧提醒保持原到期：直接写入一条历史安排，读取时不重算。
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO editorial_profiles(id,name)VALUES('hist-profile','旧资料')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO learning_review_batches(id,profile_id,week_key,timezone,start_utc,end_utc,input_json,provider,model,prompt_version)VALUES('hist-batch','hist-profile','2026-W30','UTC','2026-07-20','2026-07-27','{}','pod','old','old')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO learning_review_items(id,batch_id,position,question,answer_basis,material_ids_json)VALUES('hist-item','hist-batch',1,'旧问题','旧依据','[]')`); err != nil {
		t.Fatal(err)
	}
	oldDue := "2026-07-27T09:00:00Z"
	if _, err := s.DB.ExecContext(ctx, `UPDATE review_schedules SET due_utc=?,rule_version='review-calendar-v0',streak=2 WHERE item_id='hist-item'`, oldDue); err != nil {
		t.Fatal(err)
	}
	schedules, err := s.ListReviewSchedules(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range schedules {
		if item.ItemID == "hist-item" {
			found = true
			if item.DueUTC != oldDue || item.RuleVersion != "review-calendar-v0" || item.Streak != 2 {
				t.Fatalf("旧提醒被重算: %+v", item)
			}
		}
	}
	if !found {
		t.Fatal("旧提醒应仍可读")
	}
}
