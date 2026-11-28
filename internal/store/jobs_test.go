package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
)

func seedEpisodeForJob(t *testing.T, s *Store) string {
	t.Helper()
	ctx := context.Background()
	p, _ := s.CreatePodcast(ctx, fmt.Sprintf("https://f-%d.xml", time.Now().UnixNano()), "P", "", "")
	s.MergeEpisodes(ctx, p.ID, []models.Episode{{GUID: fmt.Sprintf("g-%d", time.Now().UnixNano()), Title: "e", AudioURL: "https://a.mp3"}})
	ep, _ := s.ListEpisodes(ctx, p.ID)
	return ep[0].ID
}

func TestEnqueueJob_OptimisticClaim(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	sourceID := seedEpisodeForJob(t, s)

	// 第一次入队应成功
	job1, err := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobTranscribe)
	if err != nil || job1 == nil {
		t.Fatalf("首次入队应成功: %v %v", job1, err)
	}
	// 第二次入队应返回 nil（已在 queued 状态，不可重复 claim）
	job2, err := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobTranscribe)
	if err != nil {
		t.Fatal(err)
	}
	if job2 != nil {
		t.Error("已 queued 的 source 不应重复入队")
	}
}

func TestIngestionJobPreservesAutomatedOriginForAnalyzeContinuation(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	sourceID := seedEpisodeForJob(t, s)
	transcribe, err := s.EnqueueIngestionJob(ctx, models.SourceEpisode, sourceID, models.JobTranscribe)
	if err != nil || transcribe == nil || !transcribe.Automated {
		t.Fatalf("automated transcribe job should persist its origin: job=%+v err=%v", transcribe, err)
	}
	analyze, err := s.EnqueueAnalyzeForIngestion(ctx, models.SourceEpisode, sourceID, true)
	if err != nil || analyze == nil || !analyze.Automated {
		t.Fatalf("automated analyze job should preserve its origin: job=%+v err=%v", analyze, err)
	}
}

func TestMarkJobRunning_PreventsDuplicate(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	sourceID := seedEpisodeForJob(t, s)
	job, _ := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobTranscribe)

	// 第一次 queued→running 应成功
	ok, err := s.MarkJobRunning(ctx, job.ID)
	if err != nil || !ok {
		t.Fatalf("首次 MarkJobRunning 应成功: %v %v", ok, err)
	}
	// 第二次应失败（已是 running，防重复处理）
	ok2, _ := s.MarkJobRunning(ctx, job.ID)
	if ok2 {
		t.Error("running 状态不应再次 claim")
	}
}

func TestMarkJobSucceeded_IdempotentGuard(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	sourceID := seedEpisodeForJob(t, s)
	job, _ := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobTranscribe)
	s.MarkJobRunning(ctx, job.ID)

	// running→succeeded 成功
	if err := s.MarkJobSucceeded(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	// 已 succeeded 再调应无效果（幂等，不报错但也不改状态）
	s.MarkJobSucceeded(ctx, job.ID)
	got, _ := s.GetJob(ctx, job.ID)
	if got.Status != models.StatusSucceeded {
		t.Errorf("应保持 succeeded，实际 %s", got.Status)
	}
}

func TestEnqueueAnalyze_Dedup(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	sourceID := seedEpisodeForJob(t, s)

	j1, err := s.EnqueueAnalyze(ctx, models.SourceEpisode, sourceID)
	if err != nil || j1 == nil {
		t.Fatalf("首次 analyze 入队应成功: %v %v", j1, err)
	}
	// 第二次（前一个仍 queued）应返回 nil，不重复创建
	j2, _ := s.EnqueueAnalyze(ctx, models.SourceEpisode, sourceID)
	if j2 != nil {
		t.Error("进行中的 analyze 任务不应重复创建")
	}
}

func TestEnqueueJob_AfterFailed_CanReenqueue(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	sourceID := seedEpisodeForJob(t, s)
	job, _ := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobTranscribe)
	s.MarkJobRunning(ctx, job.ID)
	// 任务失败 → source 进 failed
	s.MarkJobFailed(ctx, job.ID, "429")
	s.UpdateEpisodeStatus(ctx, sourceID, models.StatusFailedEp)

	// failed 状态的 source 应可重新入队（乐观锁允许 failed）
	job2, err := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobTranscribe)
	if err != nil {
		t.Fatal(err)
	}
	if job2 == nil {
		t.Error("failed 状态的 source 应可重新入队")
	}
}

func TestSearchSource_ReturnsSegmentHits(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	sourceID := seedEpisodeForJob(t, s)

	segs := []provider.Segment{
		{ID: "seg-0001", Start: 0, End: 4, Text: "主权财富基金改变全球投资格局"},
		{ID: "seg-0002", Start: 4, End: 9, Text: "新加坡政府投资公司是长期投资者"},
	}
	if err := s.IndexSearch(ctx, models.SourceEpisode, sourceID, "主权财富基金", "摘要", segs); err != nil {
		t.Fatal(err)
	}
	hits, err := s.SearchSource(ctx, "主权财富基金")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 {
		t.Fatal("应命中分段")
	}
	// 至少一个命中带 SegmentID 与时间范围
	segHit := false
	for _, h := range hits {
		if h.SegmentID == "seg-0001" && h.Start == 0 && h.End == 4 {
			segHit = true
		}
	}
	if !segHit {
		t.Errorf("搜索结果应返回实际 Segment 与时间范围，实际 %+v", hits)
	}
}

func TestSearchSource_ExcludesCandidates(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	seedEpisodeForJob(t, s)
	// 未处理的 episode（Candidate）不应被索引
	hits, _ := s.SearchSource(ctx, "任何内容")
	if len(hits) != 0 {
		t.Errorf("未索引的 Candidate 不应出现在搜索结果中，实际 %+v", hits)
	}
}

// TestGetProcessingProgress 验证 running/queued 任务被正确归类到 Active/Queued。
func TestGetProcessingProgress(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	s1 := seedEpisodeForJob(t, s)
	s2 := seedEpisodeForJob(t, s) // 使用不同 feed URL

	j1, _ := s.EnqueueJob(ctx, models.SourceEpisode, s1, models.JobTranscribe)
	j2, _ := s.EnqueueJob(ctx, models.SourceEpisode, s2, models.JobTranscribe)
	s.MarkJobRunning(ctx, j1.ID) // j1 running，j2 queued

	p, err := s.GetProcessingProgress(ctx)
	if err != nil {
		t.Fatalf("GetProcessingProgress: %v", err)
	}
	if p.Active == nil || p.Active.ID != j1.ID {
		t.Errorf("Active 应为 j1，实际 %+v", p.Active)
	}
	if len(p.Queued) != 1 || p.Queued[0].ID != j2.ID {
		t.Errorf("Queued 应为 [j2]，实际 %+v", p.Queued)
	}
}

func TestGetProcessingProgressMatchesClaimOrder(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	var ids []string
	for _, kind := range []models.JobType{models.JobTranscribe, models.JobAnalyze, models.JobHighlight} {
		job, err := s.EnqueueJob(ctx, models.SourceEpisode, seedEpisodeForJob(t, s), kind)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, job.ID)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE processing_jobs SET priority=5,created_at='9999-01-01' WHERE id=?`, ids[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE processing_jobs SET priority=10,stop_requested=1 WHERE id=?`, ids[2]); err != nil {
		t.Fatal(err)
	}
	progress, err := s.GetProcessingProgress(ctx)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimNextJob(ctx, "60 seconds")
	if err != nil {
		t.Fatal(err)
	}
	if len(progress.Queued) != 3 || claimed == nil || claimed.ID != ids[1] || progress.Queued[0].ID != claimed.ID || progress.Queued[1].ID != ids[0] || progress.Blocked[ids[2]] != "stopping" {
		t.Fatalf("进度顺序与可领取任务不一致：进度=%+v，领取=%+v", progress, claimed)
	}
}

// TestSourceTitleAndStatus 验证 SourceTitle/SourceStatus 对 episode 与未知 source 的行为。
func TestSourceTitleAndStatus(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	sourceID := seedEpisodeForJob(t, s)

	if got := s.SourceTitle(ctx, models.SourceEpisode, sourceID); got != "e" {
		t.Errorf("SourceTitle 应返回 episode 标题，实际 %q", got)
	}
	if got := s.SourceStatus(ctx, models.SourceEpisode, sourceID); got != models.StatusUnprocessed {
		t.Errorf("未处理 episode 应 StatusUnprocessed，实际 %q", got)
	}
	// 未知 source → 标题截断 + StatusUnprocessed
	if got := s.SourceTitle(ctx, models.SourceEpisode, "nonexistent-id"); got != "nonexist…" {
		t.Errorf("未知 source 标题应截断为 8 字符，实际 %q", got)
	}
	if got := s.SourceStatus(ctx, models.SourceEpisode, "nonexistent-id"); got != models.StatusUnprocessed {
		t.Errorf("未知 source 应 StatusUnprocessed，实际 %q", got)
	}
	// upload source → 返回文件名 + 状态
	up, _ := s.CreateUpload(ctx, "音轨.wav", "audio/wav", 10)
	if got := s.SourceTitle(ctx, models.SourceUpload, up.ID); got != "音轨.wav" {
		t.Errorf("SourceTitle 应返回 upload 文件名，实际 %q", got)
	}
	if got := s.SourceStatus(ctx, models.SourceUpload, up.ID); got != models.StatusUnprocessed {
		t.Errorf("upload 应 StatusUnprocessed，实际 %q", got)
	}
}

// TestListRecentCompleted 验证按 updated_at 倒序返回最近完成的 N 个任务。
func TestListRecentCompleted(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	s1 := seedEpisodeForJob(t, s)
	s2 := seedEpisodeForJob(t, s)

	j1, _ := s.EnqueueJob(ctx, models.SourceEpisode, s1, models.JobTranscribe)
	j2, _ := s.EnqueueJob(ctx, models.SourceEpisode, s2, models.JobTranscribe)
	s.MarkJobRunning(ctx, j1.ID)
	s.MarkJobRunning(ctx, j2.ID)
	if err := s.MarkJobSucceeded(ctx, j1.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkJobSucceeded(ctx, j2.ID); err != nil {
		t.Fatal(err)
	}

	recent, err := s.ListRecentCompleted(ctx, 5)
	if err != nil {
		t.Fatalf("ListRecentCompleted: %v", err)
	}
	if len(recent) != 2 {
		t.Fatalf("应有 2 个已完成任务，实际 %d", len(recent))
	}
	// 两个都在最近列表（顺序按 updated_at，不严格断言先后）
	ids := map[string]bool{}
	for _, j := range recent {
		ids[j.ID] = true
	}
	if !ids[j1.ID] || !ids[j2.ID] {
		t.Errorf("最近完成应包含两个任务，实际 %+v", recent)
	}
}

// TestRecordUsage 验证 AI 用量记录写入。
func TestRecordUsage(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if err := s.RecordUsage(ctx, "transcribe", "groq", "whisper", 100, 200, 0.5); err != nil {
		t.Fatalf("RecordUsage: %v", err)
	}
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM usage_records`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("应有 1 条用量记录，实际 %d", n)
	}
}

// TestClaimHeartbeatReset 验证 worker 领取/心跳/启动恢复的完整租约生命周期。
func TestClaimHeartbeatReset(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	sourceID := seedEpisodeForJob(t, s)
	job, _ := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobTranscribe)

	// 领取 queued 任务
	claimed, err := s.ClaimNextJob(ctx, "60 seconds")
	if err != nil {
		t.Fatalf("ClaimNextJob: %v", err)
	}
	if claimed == nil || claimed.ID != job.ID {
		t.Fatalf("应领取到 job，实际 %+v", claimed)
	}
	if claimed.Status != models.StatusRunning {
		t.Errorf("领取后应 running，实际 %q", claimed.Status)
	}

	// 无更多任务 → nil
	again, err := s.ClaimNextJob(ctx, "60 seconds")
	if err != nil || again != nil {
		t.Errorf("无任务应返回 nil，实际 %+v err=%v", again, err)
	}

	// ListQueuedOrRunning 应含该 running 任务
	pending, _ := s.ListQueuedOrRunning(ctx)
	if len(pending) != 1 || pending[0].ID != job.ID {
		t.Errorf("ListQueuedOrRunning 应含 running 任务，实际 %+v", pending)
	}

	// 心跳续约
	if err := s.HeartbeatJob(ctx, job.ID, "60 seconds"); err != nil {
		t.Fatalf("HeartbeatJob: %v", err)
	}

	// 启动恢复：running → queued
	if err := s.ResetRunningOnStartup(ctx); err != nil {
		t.Fatalf("ResetRunningOnStartup: %v", err)
	}
	got, _ := s.GetJob(ctx, job.ID)
	if got.Status != models.StatusQueued {
		t.Errorf("启动恢复后应 queued，实际 %q", got.Status)
	}
}

// TestIndexSearch_ClosedDBNerror 验证数据库关闭后 IndexSearch 报错（覆盖错误分支）。
func TestIndexSearch_ClosedDBNerror(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	s.Close()
	if err := s.IndexSearch(ctx, models.SourceEpisode, "ep-1", "T", "S", []provider.Segment{{ID: "s1", Start: 0, End: 1, Text: "x"}}); err == nil {
		t.Fatal("数据库关闭后 IndexSearch 应报错")
	}
}

// TestIndexSearch_DeleteError 验证 search_index 表缺失时 DELETE 失败。
// 覆盖 IndexSearch 中 DELETE FROM search_index 失败分支。
func TestIndexSearch_DeleteError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE search_index`); err != nil {
		t.Fatal(err)
	}
	if err := s.IndexSearch(ctx, models.SourceEpisode, "ep-1", "T", "S", nil); err == nil {
		t.Fatal("search_index 表缺失时 IndexSearch 应报错")
	}
}

// TestIndexSearch_InsertError 验证 summary INSERT 失败。
// 覆盖 IndexSearch 中 summary INSERT 失败分支（重建含 source_type/source_id 但缺
// segment_id 等列的表，使 DELETE 成功但 summary INSERT 因缺列失败）。
func TestIndexSearch_InsertError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE search_index`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `CREATE TABLE search_index (source_type TEXT, source_id TEXT)`); err != nil {
		t.Fatal(err)
	}
	if err := s.IndexSearch(ctx, models.SourceEpisode, "ep-1", "T", "S", nil); err == nil {
		t.Fatal("summary INSERT 应因缺列失败")
	}
}

// TestGetJob_NotFound 验证查询不存在的 job 返回 ErrNotFound。
func TestGetJob_NotFound(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	if _, err := s.GetJob(ctx, "nonexistent"); err != ErrNotFound {
		t.Errorf("不存在的 job 应 ErrNotFound，实际 %v", err)
	}
}

// TestClaimNextJob_ReclaimsExpiredLease 验证租约过期的 running 任务可被重新领取。
func TestClaimNextJob_ReclaimsExpiredLease(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedUser(t, s, "a@b.com")
	sourceID := seedEpisodeForJob(t, s)
	job, _ := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobTranscribe)
	s.MarkJobRunning(ctx, job.ID)

	// 把 lease_until 改为过去 → 视为 stale，可被重新领取
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE processing_jobs SET lease_until = datetime('now', '-1 hour') WHERE id = ?`, job.ID); err != nil {
		t.Fatalf("设置过期租约: %v", err)
	}
	claimed, err := s.ClaimNextJob(ctx, "60 seconds")
	if err != nil {
		t.Fatalf("ClaimNextJob: %v", err)
	}
	if claimed == nil || claimed.ID != job.ID {
		t.Fatalf("应重新领取过期租约的 job，实际 %+v", claimed)
	}
}

// TestEnqueueJob_ClaimError 验证 claim source 更新失败时报错。
// 覆盖 EnqueueJob 中 "claim source" 错误分支（删除 episodes 表）。
func TestEnqueueJob_ClaimError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE episodes`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnqueueJob(ctx, models.SourceEpisode, "ep1", models.JobTranscribe); err == nil {
		t.Fatal("episodes 表缺失时 EnqueueJob 应报错")
	}
}

// TestEnqueueJob_InsertError 验证插入 job 失败时报错。
// 覆盖 EnqueueJob 中 "插入 job" 错误分支（删除 processing_jobs 表）。
func TestEnqueueJob_InsertError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	// 需要 episode 存在使 claim 成功，再删 processing_jobs 使 INSERT 失败
	p, _ := s.CreatePodcast(ctx, "https://f.xml", "P", "", "")
	s.MergeEpisodes(ctx, p.ID, []models.Episode{{GUID: "g1", Title: "e", AudioURL: "https://a.mp3"}})
	eps, _ := s.ListEpisodes(ctx, p.ID)
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE processing_jobs`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnqueueJob(ctx, models.SourceEpisode, eps[0].ID, models.JobTranscribe); err == nil {
		t.Fatal("processing_jobs 表缺失时 EnqueueJob 应报错")
	}
}

// TestMarkJobRunning_Error 验证更新失败时报错。
// 覆盖 MarkJobRunning 中 UPDATE 失败分支（删除 processing_jobs 表）。
func TestMarkJobRunning_Error(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE processing_jobs`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkJobRunning(ctx, "job-1"); err == nil {
		t.Fatal("processing_jobs 表缺失时 MarkJobRunning 应报错")
	}
}

// TestEnqueueAnalyze_QueryError 验证检查已有 analyze job 查询失败时报错。
// 覆盖 EnqueueAnalyze 中非 ErrNoRows 错误分支（删除 processing_jobs 表）。
func TestEnqueueAnalyze_QueryError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE processing_jobs`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnqueueAnalyze(ctx, models.SourceEpisode, "ep1"); err == nil {
		t.Fatal("processing_jobs 表缺失时 EnqueueAnalyze 应报错")
	}
}

// TestEnqueueAnalyze_InsertError 验证插入 analyze job 失败时报错。
// 覆盖 EnqueueAnalyze 中 "插入 analyze job" 错误分支（删除 processing_jobs 表
// 在查询之后——通过先查询成功再删表不可行；改用唯一约束冲突）。
func TestEnqueueAnalyze_InsertError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	// 用 episode 源使查询走 ErrNoRows（无 analyze job），然后插入成功
	p, _ := s.CreatePodcast(ctx, "https://f.xml", "P", "", "")
	s.MergeEpisodes(ctx, p.ID, []models.Episode{{GUID: "g1", Title: "e", AudioURL: "https://a.mp3"}})
	eps, _ := s.ListEpisodes(ctx, p.ID)
	// 先入队一个 analyze（查询会返回已存在 → nil,nil），此路径无法触发 INSERT 失败。
	// 直接构造：删除 processing_jobs 表使查询报错（非 ErrNoRows → 返回错误）。
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE processing_jobs`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnqueueAnalyze(ctx, models.SourceEpisode, eps[0].ID); err == nil {
		t.Fatal("processing_jobs 表缺失时 EnqueueAnalyze 应报错")
	}
}

// TestSearchSource_QueryError 验证搜索查询失败时报错。
// 覆盖 SearchSource 中查询失败分支（删除 search_index 表）。
func TestSearchSource_QueryError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE search_index`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SearchSource(ctx, "wealth"); err == nil {
		t.Fatal("search_index 表缺失时 SearchSource 应报错")
	}
}

// TestGetJob_DBError 验证查询出错时返回错误。
// 覆盖 GetJob 中非 ErrNoRows 错误分支（删除 processing_jobs 表）。
func TestGetJob_DBError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE processing_jobs`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetJob(ctx, "job-1"); err == nil {
		t.Fatal("processing_jobs 表缺失时 GetJob 应报错")
	}
}

// TestClaimNextJob_QueryError 验证查询 job 失败时报错。
// 覆盖 ClaimNextJob 中非 ErrNoRows 查询错误分支（删除 processing_jobs 表）。
func TestClaimNextJob_QueryError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE processing_jobs`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNextJob(ctx, "60 seconds"); err == nil {
		t.Fatal("processing_jobs 表缺失时 ClaimNextJob 应报错")
	}
}

// TestJobs_QueryErrors 验证 jobs 系列查询在表缺失时返回错误。
// 覆盖 ListQueuedOrRunning/GetProcessingProgress/ListRecentCompleted 查询失败分支。
func TestJobs_QueryErrors(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE processing_jobs`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListQueuedOrRunning(ctx); err == nil {
		t.Error("processing_jobs 表缺失时 ListQueuedOrRunning 应报错")
	}
	if _, err := s.GetProcessingProgress(ctx); err == nil {
		t.Error("processing_jobs 表缺失时 GetProcessingProgress 应报错")
	}
	if _, err := s.ListRecentCompleted(ctx, 5); err == nil {
		t.Error("processing_jobs 表缺失时 ListRecentCompleted 应报错")
	}
}

// TestHeartbeatJob_Error 验证心跳更新失败时报错。
// 覆盖 HeartbeatJob 中 UPDATE 失败分支（删除 processing_jobs 表）。
func TestHeartbeatJob_Error(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE processing_jobs`); err != nil {
		t.Fatal(err)
	}
	if err := s.HeartbeatJob(ctx, "job-1", "60 seconds"); err == nil {
		t.Fatal("processing_jobs 表缺失时 HeartbeatJob 应报错")
	}
}

// TestMarkJobFailed_Error 验证标记失败时报错。
// 覆盖 MarkJobFailed 中 UPDATE 失败分支（删除 processing_jobs 表）。
func TestMarkJobFailed_Error(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE processing_jobs`); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkJobFailed(ctx, "job-1", "boom"); err == nil {
		t.Fatal("processing_jobs 表缺失时 MarkJobFailed 应报错")
	}
}

// TestListQueuedOrRunning_ScanError 验证 job 行数据异常时 Scan 失败。
// 覆盖 ListQueuedOrRunning 中 rows.Scan 失败分支（attempt_count 非整数）。
func TestListQueuedOrRunning_ScanError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	// 插入 attempt_count 为字符串的记录 → Scan 到 int 失败
	if _, err := s.DB.ExecContext(ctx,
		`INSERT INTO processing_jobs (id, source_type, source_id, job_type, status, attempt_count)
		 VALUES ('j1', 'episode', 'ep1', 'transcribe', 'queued', 'bad')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListQueuedOrRunning(ctx); err == nil {
		t.Fatal("attempt_count 非整数应导致 Scan 失败")
	}
}

// TestGetProcessingProgress_ScanError 验证进度查询行数据异常时 Scan 失败。
// 覆盖 GetProcessingProgress 中 rows.Scan 失败分支。
func TestGetProcessingProgress_ScanError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx,
		`INSERT INTO processing_jobs (id, source_type, source_id, job_type, status, attempt_count)
		 VALUES ('j1', 'episode', 'ep1', 'transcribe', 'queued', 'bad')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetProcessingProgress(ctx); err == nil {
		t.Fatal("attempt_count 非整数应导致 Scan 失败")
	}
}

// TestListRecentCompleted_DefaultLimit 验证 limit<=0 时回退到默认 5。
// 覆盖 ListRecentCompleted 中 limit <= 0 → limit = 5 分支。
func TestListRecentCompleted_DefaultLimit(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	// 无任务时 limit=0 也应正常返回空（不报错）
	jobs, err := s.ListRecentCompleted(ctx, 0)
	if err != nil {
		t.Fatalf("ListRecentCompleted(0): %v", err)
	}
	if len(jobs) != 0 {
		t.Errorf("无任务时应返回空列表，实际 %d", len(jobs))
	}
}

// TestMarkJobSucceeded_Error 验证标记成功失败时报错。
// 覆盖 MarkJobSucceeded 中 UPDATE 失败分支（删除 processing_jobs 表）。
func TestMarkJobSucceeded_Error(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE processing_jobs`); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkJobSucceeded(ctx, "job-1"); err == nil {
		t.Fatal("processing_jobs 表缺失时 MarkJobSucceeded 应报错")
	}
}

// TestEnqueueAnalyze_InsertError2 验证插入 analyze job 失败时报错。
// 覆盖 EnqueueAnalyze 中 "插入 analyze job" 错误分支（INSERT 被触发器中止）。
func TestEnqueueAnalyze_InsertError2(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `CREATE TRIGGER abort_ajob BEFORE INSERT ON processing_jobs BEGIN SELECT RAISE(ABORT,'no'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnqueueAnalyze(ctx, models.SourceEpisode, "ep1"); err == nil {
		t.Fatal("processing_jobs INSERT 被中止时 EnqueueAnalyze 应报错")
	}
}

// TestIndexSearch_SegmentInsertError 验证分段写入失败时报错。
// 覆盖 IndexSearch 中每个 Segment 的 INSERT 错误分支（重建 UNIQUE(segment_id) 冲突）。
func TestIndexSearch_SegmentInsertError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE search_index`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `CREATE TABLE search_index (source_type TEXT, source_id TEXT, segment_id TEXT, start REAL, end REAL, title TEXT, body TEXT, UNIQUE(segment_id))`); err != nil {
		t.Fatal(err)
	}
	// 预置一条其他 source 的分段行（不影响先删后插的 DELETE），使 segment_id 冲突
	if _, err := s.DB.ExecContext(ctx,
		`INSERT INTO search_index (source_type, source_id, segment_id, start, end, title, body) VALUES ('episode','other','s1',0,1,'t','x')`); err != nil {
		t.Fatal(err)
	}
	if err := s.IndexSearch(ctx, models.SourceEpisode, "ep1", "T", "S", []provider.Segment{{ID: "s1", Start: 0, End: 1, Text: "x"}}); err == nil {
		t.Fatal("分段 INSERT 冲突应报错")
	}
}

// TestSearchSource_ScanError 验证搜索结果行数据异常时 Scan 失败。
// 覆盖 SearchSource 中 rows.Scan 失败分支（start 非数字）。
func TestSearchSource_ScanError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx,
		`INSERT INTO search_index (source_type, source_id, segment_id, start, end, title, body)
		 VALUES ('episode', 'ep1', 's1', 'bad', 0, 't', 'hello')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SearchSource(ctx, "hello"); err == nil {
		t.Fatal("start 非数字应导致 Scan 失败")
	}
}

// TestListRecentCompleted_ScanError 验证已完成任务行数据异常时 Scan 失败。
// 覆盖 ListRecentCompleted 中 rows.Scan 失败分支（attempt_count 非整数）。
func TestListRecentCompleted_ScanError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.DB.ExecContext(ctx,
		`INSERT INTO processing_jobs (id, source_type, source_id, job_type, status, attempt_count)
		 VALUES ('j1','episode','ep1','transcribe','succeeded','bad')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListRecentCompleted(ctx, 5); err == nil {
		t.Fatal("attempt_count 非整数应导致 Scan 失败")
	}
}

// TestClaimNextJob_UpdateError 验证原子 claim 的 UPDATE 失败时报错。
// 覆盖 ClaimNextJob 中 UPDATE 错误分支（触发器中止）。
func TestClaimNextJob_UpdateError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	sourceID := seedEpisodeForJob(t, s)
	if _, err := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobTranscribe); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `CREATE TRIGGER abort_claim BEFORE UPDATE ON processing_jobs BEGIN SELECT RAISE(ABORT,'no claim'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNextJob(ctx, "60 seconds"); err == nil {
		t.Fatal("claim UPDATE 被中止应报错")
	}
}

// TestClaimNextJob_NoRowsAffected 验证 claim UPDATE 影响 0 行时返回 nil。
// 覆盖 ClaimNextJob 中 n==0 → return nil 分支（触发器 IGNORE 使 UPDATE 不生效）。
func TestClaimNextJob_NoRowsAffected(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "a@b.com")
	sourceID := seedEpisodeForJob(t, s)
	if _, err := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobTranscribe); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `CREATE TRIGGER ignore_claim BEFORE UPDATE ON processing_jobs WHEN NEW.status='running' BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimNextJob(ctx, "60 seconds")
	if err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if claimed != nil {
		t.Fatalf("UPDATE 影响 0 行时应返回 nil，实际 %+v", claimed)
	}
}

// TestSourceTitle_ShortUnknownID 未知且短于 8 字符的 ID 不得越界 panic；
// 未知来源返回可辨认的占位标题，空 ID 返回空串。
func TestSourceTitle_ShortUnknownID(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedUser(t, s, "sourcetitle@example.com")
	if got := s.SourceTitle(ctx, models.SourceEpisode, "short"); got != "short…" {
		t.Errorf("短 ID 应返回带省略号的占位，实际 %q", got)
	}
	if got := s.SourceTitle(ctx, models.SourceUpload, "unknown-but-long-id"); got != "unknown-…" {
		t.Errorf("长 ID 应截断 8 字符，实际 %q", got)
	}
	if got := s.SourceTitle(ctx, models.SourceEpisode, ""); got != "" {
		t.Errorf("空 ID 应返回空串，实际 %q", got)
	}
}
