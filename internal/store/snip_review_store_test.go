package store

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/woyin/orangecast/internal/models"
)

// TestEnrollExcerptInReviewKeepsPauseAndDue 证明"加入每日回顾"是零模型调用、
// 幂等，且不重置 Owner 已有的暂停状态与到期时间，也不混入每周生成批次。
func TestEnrollExcerptInReviewKeepsPauseAndDue(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	_, snap := seedLearningExcerpt(t, s)
	ex, err := s.CreateLearningExcerpt(ctx, snap, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	itemID, err := s.EnrollExcerptInReview(ctx, ex.ID, now)
	if err != nil || itemID == "" {
		t.Fatalf("首次入榜: %v", err)
	}
	// 重复入榜返回同一题，不产生重复列表项。
	again, err := s.EnrollExcerptInReview(ctx, ex.ID, now.Add(time.Hour))
	if err != nil || again != itemID {
		t.Fatalf("重复入榜应幂等: %s vs %s (%v)", again, itemID, err)
	}
	var batches int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM learning_review_batches WHERE week_key=?`, "enrolled:snip:"+ex.ID).Scan(&batches); err != nil || batches != 1 {
		t.Fatalf("入榜批次数量 want 1, got %d (%v)", batches, err)
	}

	// 已有的进行中排期也不应被重复入队改到今天。
	future := reviewTime(now.AddDate(0, 0, 8))
	if _, err := s.DB.ExecContext(ctx, `UPDATE review_schedules SET due_utc=? WHERE item_id=?`, future, itemID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnrollExcerptInReview(ctx, ex.ID, now); err != nil {
		t.Fatal(err)
	}
	var unchanged, rule string
	if err := s.DB.QueryRowContext(ctx, `SELECT due_utc,rule_version FROM review_schedules WHERE item_id=?`, itemID).Scan(&unchanged, &rule); err != nil || unchanged != future || rule != "review-calendar-v2" {
		t.Fatalf("重复入队后的到期或规则变化: %s %s %v", unchanged, rule, err)
	}

	// Owner 暂停本题并手动改到期；再次入榜不得把状态改回 active，也不得改到期。
	if err := s.ChangeReviewSchedule(ctx, itemID, "11111111-1111-4111-8111-111111111111", 1, ReviewScheduleChange{Action: "pause"}, now); err != nil {
		t.Fatalf("暂停: %v", err)
	}
	manualDue := reviewTime(now.AddDate(0, 0, 9))
	if _, err := s.DB.ExecContext(ctx, `UPDATE review_schedules SET due_utc=? WHERE item_id=?`, manualDue, itemID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnrollExcerptInReview(ctx, ex.ID, now.AddDate(0, 0, 1)); err != nil {
		t.Fatalf("暂停后再次入榜: %v", err)
	}
	var status, due string
	if err := s.DB.QueryRowContext(ctx, `SELECT status,due_utc FROM review_schedules WHERE item_id=?`, itemID).Scan(&status, &due); err != nil {
		t.Fatal(err)
	}
	if status != "paused" || due != manualDue {
		t.Fatalf("入榜重置了 Owner 的暂停或到期: status=%s due=%s", status, due)
	}

	// 删除片段后，它的入榜批次与安排一并清理，不留孤儿列表项。
	if err := s.DeleteLearningExcerpt(ctx, ex.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM learning_review_batches WHERE week_key=?`, "enrolled:snip:"+ex.ID).Scan(&batches); err != nil || batches != 0 {
		t.Fatalf("删除片段后入榜批次应清理, got %d (%v)", batches, err)
	}
	var schedules int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM review_schedules WHERE item_id=?`, itemID).Scan(&schedules); err != nil || schedules != 0 {
		t.Fatalf("删除片段后安排应清理, got %d (%v)", schedules, err)
	}
}

// TestEnrollExcerptInReviewConcurrentSingleItem 证明并发入榜只产生一条列表项。
func TestEnrollExcerptInReviewConcurrentSingleItem(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	_, snap := seedLearningExcerpt(t, s)
	ex, err := s.CreateLearningExcerpt(ctx, snap, []string{"b"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	const n = 6
	ids := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ids[i], errs[i] = s.EnrollExcerptInReview(ctx, ex.ID, now)
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("并发入榜 %d 失败: %v", i, errs[i])
		}
		if ids[i] != ids[0] {
			t.Fatalf("并发入榜产生了不同题目: %v", ids)
		}
	}
	var items int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM learning_review_items i JOIN learning_review_batches b ON b.id=i.batch_id WHERE b.week_key=?`, "enrolled:snip:"+ex.ID).Scan(&items); err != nil || items != 1 {
		t.Fatalf("并发入榜题目数量 want 1, got %d (%v)", items, err)
	}
}

// TestAdjustExcerptWindowIsAtomicOnFailure 证明调边失败时区间与进度保持原值，
// 且成功后进度被夹回新区间。
func TestAdjustExcerptWindowIsAtomicOnFailure(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	ep, snap := seedLearningExcerpt(t, s)
	ex, err := s.CreateLearningExcerpt(ctx, snap, []string{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}
	p := &models.ListeningProgress{Mode: "excerpt", SourceType: models.SourceEpisode, SourceID: ep, ExcerptID: ex.ID, AudioSHA256: ex.AudioSHA256, ItemOffsetSeconds: 48, Speed: 1}
	if _, err := s.SaveListeningProgressCAS(ctx, p, 0); err != nil {
		t.Fatal(err)
	}
	// 触发写入失败：唯一约束阻止区间改成已存在的 20–40。
	if _, err := s.CreateLearningExcerpt(ctx, snap, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdjustLearningExcerptWindow(ctx, ex.ID, "shrink_end"); !errors.Is(err, ErrConflict) {
		t.Fatalf("期望唯一冲突, got %v", err)
	}
	got, err := s.GetLearningExcerpt(ctx, ex.ID)
	if err != nil || len(got.SegmentIDs) != 3 || got.EndSeconds != 50 {
		t.Fatalf("调边失败后区间被改动: %+v (%v)", got, err)
	}
	progress, err := s.GetLearningExcerptProgress(ctx, models.SourceEpisode, ep, ex.ID)
	if err != nil || progress.ItemOffsetSeconds != 48 {
		t.Fatalf("调边失败后进度被改动: %+v (%v)", progress, err)
	}
}

// TestExcerptQueueFollowsWindowAfterAdjust 证明调边后队列条目、续听进度与
// 离线导出所用的区间都来自同一条冻结记录，不会出现三处不一致。
func TestExcerptQueueFollowsWindowAfterAdjust(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	ep, snap := seedLearningExcerpt(t, s)
	ex, err := s.CreateLearningExcerpt(ctx, snap, []string{"b"})
	if err != nil {
		t.Fatal(err)
	}
	q, err := s.GetListeningQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	q = queueChange(t, s, q, ListeningQueueChange{Action: "add", SourceType: models.SourceEpisode, SourceID: ep, Mode: "excerpt", ExcerptID: ex.ID})
	if len(q.Items) != 1 || q.Items[0].StartSeconds != 30 || q.Items[0].EndSeconds != 40 {
		t.Fatalf("入队区间: %+v", q.Items)
	}
	p := &models.ListeningProgress{Mode: "excerpt", SourceType: models.SourceEpisode, SourceID: ep, ExcerptID: ex.ID, AudioSHA256: ex.AudioSHA256, ItemOffsetSeconds: 39, Speed: 1}
	if _, err := s.SaveListeningProgressCAS(ctx, p, 0); err != nil {
		t.Fatal(err)
	}

	// 向前扩展一句：区间变为 20–40，队列与进度都跟随。
	if _, err := s.AdjustLearningExcerptWindow(ctx, ex.ID, "expand_start"); err != nil {
		t.Fatal(err)
	}
	q, err = s.GetListeningQueue(ctx)
	if err != nil || len(q.Items) != 1 || q.Items[0].StartSeconds != 20 || q.Items[0].EndSeconds != 40 {
		t.Fatalf("调边后队列区间: %+v (%v)", q.Items, err)
	}
	identity, err := s.CheckListeningIdentity(ctx, models.ListeningQueueItem{SourceType: models.SourceEpisode, SourceID: ep, Mode: "excerpt", ExcerptID: ex.ID, AudioSHA256: ex.AudioSHA256})
	if err != nil || !identity.Available || identity.StartSeconds != 20 || identity.EndSeconds != 40 || identity.SnapshotVersion != 1 {
		t.Fatalf("调边后播放身份: %+v (%v)", identity, err)
	}
	progress, err := s.GetLearningExcerptProgress(ctx, models.SourceEpisode, ep, ex.ID)
	if err != nil || progress.StartSeconds != 20 || progress.EndSeconds != 40 || progress.ItemOffsetSeconds != 39 {
		t.Fatalf("调边后续听: %+v (%v)", progress, err)
	}

	// 收缩结尾到只余一句：进度被夹回新区间，不会停在窗口外。
	if _, err := s.AdjustLearningExcerptWindow(ctx, ex.ID, "shrink_end"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdjustLearningExcerptWindow(ctx, ex.ID, "shrink_end"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetLearningExcerpt(ctx, ex.ID)
	if err != nil || len(got.SegmentIDs) != 1 || got.StartSeconds != 20 || got.EndSeconds != 30 {
		t.Fatalf("收缩后区间: %+v (%v)", got, err)
	}
	progress, err = s.GetLearningExcerptProgress(ctx, models.SourceEpisode, ep, ex.ID)
	if err != nil || progress.ItemOffsetSeconds != 30 {
		t.Fatalf("进度应夹回 20–30: %+v (%v)", progress, err)
	}
	// 重复保存同一区间不产生重复列表项。
	again, err := s.CreateLearningExcerpt(ctx, snap, []string{"a"})
	if err != nil || again.ID != ex.ID {
		t.Fatalf("重复保存应命中同一条: %s vs %s (%v)", again.ID, ex.ID, err)
	}
	list, err := s.ListLearningExcerptsForSource(ctx, models.SourceEpisode, ep)
	if err != nil || len(list) != 1 {
		t.Fatalf("列表不应重复: %d (%v)", len(list), err)
	}
}

// TestBoundaryCalibrationProposalDoesNotChangeWindow 证明 AI 校准建议本身不改区间，
// 只有 Owner 明确采用才改；来源撤回后不能继续采用。
func TestBoundaryCalibrationProposalDoesNotChangeWindow(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	ep, snap := seedLearningExcerpt(t, s)
	ex, err := s.CreateLearningExcerpt(ctx, snap, []string{"b"})
	if err != nil {
		t.Fatal(err)
	}
	cal, err := s.CreateBoundaryCalibration(ctx, BoundaryCalibrationCommand{
		ExcerptID:        ex.ID,
		ProposedSegments: []string{"a", "b", "c"},
		Rationale:        "整句更完整",
		Provider:         "fake",
		Model:            "fake-model",
	})
	if err != nil {
		t.Fatalf("创建建议: %v", err)
	}
	if cal.Status != "proposed" || cal.ProposedStartSeconds != 20 || cal.ProposedEndSeconds != 50 {
		t.Fatalf("建议内容不符: %+v", cal)
	}
	// 建议不改区间。
	unchanged, err := s.GetLearningExcerpt(ctx, ex.ID)
	if err != nil || len(unchanged.SegmentIDs) != 1 || unchanged.StartSeconds != 30 {
		t.Fatalf("建议改动了区间: %+v (%v)", unchanged, err)
	}
	// 重复建议幂等。
	dup, err := s.CreateBoundaryCalibration(ctx, BoundaryCalibrationCommand{
		ExcerptID: ex.ID, ProposedSegments: []string{"a", "b", "c"},
		Provider: "fake", Model: "fake-model",
	})
	if err != nil || dup.ID != cal.ID {
		t.Fatalf("重复建议应幂等: %s vs %s (%v)", dup.ID, cal.ID, err)
	}
	// 编造的 Segment ID 被拒绝。
	if _, err := s.CreateBoundaryCalibration(ctx, BoundaryCalibrationCommand{
		ExcerptID: ex.ID, ProposedSegments: []string{"a", "fake"}, Provider: "fake", Model: "fake-model",
	}); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("编造 ID 应被拒绝, got %v", err)
	}
	// 与现有区间完全无关的窗口不是校准。
	if _, err := s.CreateBoundaryCalibration(ctx, BoundaryCalibrationCommand{
		ExcerptID: ex.ID, ProposedSegments: []string{"c"}, Provider: "fake", Model: "fake-model",
	}); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("不相交窗口应被拒绝, got %v", err)
	}

	// Owner 明确采用：区间改变，建议标记为已采用。
	adopted, err := s.AdoptBoundaryCalibration(ctx, cal.ID)
	if err != nil || len(adopted.SegmentIDs) != 3 || adopted.StartSeconds != 20 || adopted.EndSeconds != 50 {
		t.Fatalf("采用建议: %+v (%v)", adopted, err)
	}
	if again, err := s.AdoptBoundaryCalibration(ctx, cal.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("重复采用应冲突, got %+v (%v)", again, err)
	}
	history, err := s.ListBoundaryCalibrations(ctx, ex.ID, 10)
	if err != nil || len(history) != 1 || history[0].Status != "adopted" {
		t.Fatalf("建议历史: %+v (%v)", history, err)
	}

	// 来源撤回（原音被替换）后不能继续采用新建议。
	second, err := s.CreateLearningExcerpt(ctx, snap, []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := s.CreateBoundaryCalibration(ctx, BoundaryCalibrationCommand{
		ExcerptID: second.ID, ProposedSegments: []string{"a", "b"}, Provider: "fake", Model: "fake-model",
	})
	if err != nil {
		t.Fatalf("第二条建议: %v", err)
	}
	if err := s.UpsertEvidenceAudio(ctx, models.SourceEpisode, ep, "new.mp3", "mp3", 100, "replaced"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdoptBoundaryCalibration(ctx, pending.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("来源撤回后应采用失败, got %v", err)
	}
	kept, err := s.GetLearningExcerpt(ctx, second.ID)
	if err != nil || len(kept.SegmentIDs) != 1 || kept.SegmentIDs[0] != "a" {
		t.Fatalf("采用失败后区间被改动: %+v (%v)", kept, err)
	}
}
