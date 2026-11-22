package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

// TestEpisodeSummaryText 验证总结口播稿的拼接规则与预算截断。
func TestEpisodeSummaryText(t *testing.T) {
	card := provider.KnowledgeCard{
		Title:   "主动回忆",
		Summary: provider.CitedText{Text: "用自己的例子检验理解"},
		KeyPoints: []provider.KeyPoint{
			{Content: "A"}, {Content: "B", Description: "说明B"}, {Content: ""},
			{Content: "C"}, {Content: "D"}, {Content: "E"}, {Content: "F"},
		},
	}
	got := episodeSummaryText(card, 0)
	for _, want := range []string{"《主动回忆》。", "用自己的例子检验理解。", "要点：A。", "要点：B，说明B。"} {
		if !strings.Contains(got, want) {
			t.Fatalf("口播稿缺少 %q: %s", want, got)
		}
	}
	if strings.Contains(got, "要点：F") {
		t.Fatalf("要点应最多 5 条: %s", got)
	}
	if empty := episodeSummaryText(provider.KnowledgeCard{}, 100); empty != "" {
		t.Fatalf("空卡片应返回空文本: %q", empty)
	}
	if clipped := episodeSummaryText(card, 10); len([]rune(clipped)) > 10 {
		t.Fatalf("应按预算截断: %q", clipped)
	}
}

// TestSynthesizeEpisodeSummaryBranches 覆盖无卡片、预算用尽、创建、缓存命中与坏载荷。
func TestSynthesizeEpisodeSummaryBranches(t *testing.T) {
	s, w := newTestWorker(t)
	ctx := context.Background()
	if err := os.MkdirAll(w.narrationDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sourceID := seedEpisode(t, s)
	job, err := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobAnalyze)
	if err != nil || job == nil {
		t.Fatalf("任务播种失败: %v %v", job, err)
	}
	nar := &taskNarration{available: true}
	bundle := &provider.ProviderBundle{Narration: nar}
	snap := narrationTaskSnapshot{Voice: "Kore"}
	procJob := &models.ProcessingJob{ID: job.ID, SourceType: models.SourceEpisode, SourceID: sourceID}

	// 无卡片：回落到逐段解说。
	if called, done, err := w.synthesizeEpisodeSummary(ctx, procJob, bundle, snap, "fake", 0, 1); err != nil || called || done {
		t.Fatalf("无卡片应跳过: %v %v %v", called, done, err)
	}
	// 预算已用尽。
	if called, done, err := w.synthesizeEpisodeSummary(ctx, procJob, bundle, snap, "fake", 1, 1); err != nil || called || done {
		t.Fatalf("预算用尽应跳过: %v %v %v", called, done, err)
	}

	// 种一张当前知识卡片。
	payload := `{"title":"总结标题","summary":{"text":"这是本期摘要。"},"keyPoints":[{"content":"要点一","description":"说明一"}]}`
	ver, err := s.CreateArtifactVersion(ctx, models.SourceEpisode, sourceID, store.KindKnowledgeCard, "fake", "m", "1", job.ID, payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentVersion(ctx, models.SourceEpisode, sourceID, store.KindKnowledgeCard, ver); err != nil {
		t.Fatal(err)
	}
	called, done, err := w.synthesizeEpisodeSummary(ctx, procJob, bundle, snap, "fake", 0, 1)
	if err != nil || !called || !done || nar.calls != 1 {
		t.Fatalf("首次应创建并只调用一次: %v %v %v calls=%d", called, done, err, nar.calls)
	}
	if !strings.Contains(nar.lastText, "总结标题") {
		t.Fatalf("口播稿应含标题: %q", nar.lastText)
	}
	called2, done2, err2 := w.synthesizeEpisodeSummary(ctx, procJob, bundle, snap, "fake", 0, 1)
	if err2 != nil || called2 || !done2 || nar.calls != 1 {
		t.Fatalf("相同输入应命中缓存不重复调用: %v %v %v calls=%d", called2, done2, err2, nar.calls)
	}

	// 坏载荷：明确报错而不是静默跳过。
	badVer, err := s.CreateArtifactVersion(ctx, models.SourceEpisode, sourceID, store.KindKnowledgeCard, "fake", "m", "1", job.ID, "not-json")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentVersion(ctx, models.SourceEpisode, sourceID, store.KindKnowledgeCard, badVer); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.synthesizeEpisodeSummary(ctx, procJob, bundle, snap, "fake", 0, 1); err == nil {
		t.Fatal("坏载荷应报错")
	}
}

// TestSynthesizeEpisodeSummaryErrors 覆盖合成失败、目录不可用与半写音频三类错误。
func TestSynthesizeEpisodeSummaryErrors(t *testing.T) {
	s, w := newTestWorker(t)
	ctx := context.Background()
	if err := os.MkdirAll(w.narrationDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sourceID := seedEpisode(t, s)
	job, err := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobAnalyze)
	if err != nil || job == nil {
		t.Fatalf("任务播种失败: %v %v", job, err)
	}
	payload := `{"title":"标题","summary":{"text":"摘要。"}}`
	ver, err := s.CreateArtifactVersion(ctx, models.SourceEpisode, sourceID, store.KindKnowledgeCard, "fake", "m", "1", job.ID, payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentVersion(ctx, models.SourceEpisode, sourceID, store.KindKnowledgeCard, ver); err != nil {
		t.Fatal(err)
	}
	procJob := &models.ProcessingJob{ID: job.ID, SourceType: models.SourceEpisode, SourceID: sourceID}
	snap := narrationTaskSnapshot{Voice: "Kore"}

	// 合成失败：已发起调用（可能已计费），返回错误。
	boom := &provider.ProviderBundle{Narration: &taskNarration{available: true, synthErr: errors.New("boom")}}
	if called, done, err := w.synthesizeEpisodeSummary(ctx, procJob, boom, snap, "fake", 0, 1); err == nil || !called || done {
		t.Fatalf("合成失败应报错且计为已调用: %v %v %v", called, done, err)
	}

	// 发布目标被同名目录占用：rename 失败，临时文件被清理。
	blockedDir := t.TempDir()
	w.narrationDir = blockedDir
	finalName := fmt.Sprintf("episode_%s_%s_1.wav", sourceID, episodeSummaryItemID)
	if err := os.MkdirAll(filepath.Join(blockedDir, finalName), 0o755); err != nil {
		t.Fatal(err)
	}
	good := &provider.ProviderBundle{Narration: &taskNarration{available: true}}
	if _, _, err := w.synthesizeEpisodeSummary(ctx, procJob, good, snap, "fake", 0, 1); err == nil {
		t.Fatal("发布目标被占用应报错")
	}

	// 半写音频：ffprobe 拒绝，临时文件被清理。
	w.narrationDir = t.TempDir()
	garbage := &provider.ProviderBundle{Narration: &taskNarration{available: true, garbage: true}}
	if _, _, err := w.synthesizeEpisodeSummary(ctx, procJob, garbage, snap, "fake", 0, 1); err == nil {
		t.Fatal("半写音频应报错")
	}
	if matches, _ := filepath.Glob(filepath.Join(w.narrationDir, "*.tmp")); len(matches) != 0 {
		t.Fatalf("应清理临时文件: %v", matches)
	}
}

// TestNarrationTask_SummaryEdgeCases 覆盖预算回落、目录失败、坏卡片与空卡片分支。
func TestNarrationTask_SummaryEdgeCases(t *testing.T) {
	ctx := context.Background()

	// 预算配置为 0 时回落到 1，并按总结语音路径执行。
	s, w := newTestWorker(t)
	w.WithNarrationCallBudget(0)
	sourceID := seedEpisode(t, s)
	seedCurrentHighlight(t, s, models.SourceEpisode, sourceID, twoHighlights())
	if _, err := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobAnalyze); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE processing_jobs SET status='succeeded' WHERE source_id=?`, sourceID); err != nil {
		t.Fatal(err)
	}
	nar := &taskNarration{available: true}
	w.bundleFor = func(*models.ProcessingJob) (*provider.ProviderBundle, error) {
		return &provider.ProviderBundle{Narration: nar}, nil
	}
	job, err := w.EnqueueNarrationJob(ctx, models.SourceEpisode, sourceID, "", "zh")
	if err != nil || job == nil {
		t.Fatalf("入队失败: %v %v", job, err)
	}
	if err := w.ProcessOne(ctx); err != nil {
		t.Fatalf("解说任务失败: %v", err)
	}
	exec, _ := s.GetJobExecution(ctx, job.ID)
	if !strings.Contains(exec.ResultJSON, `"limit":1`) {
		t.Fatalf("预算 0 应回落到 1: %s", exec.ResultJSON)
	}

	// 当前卡片载荷损坏：总结语音失败记入 partial_failure，任务本身仍完成。
	s3, w3 := newTestWorker(t)
	source3 := seedEpisode(t, s3)
	seedCurrentHighlight(t, s3, models.SourceEpisode, source3, twoHighlights())
	cardJob3, err := s3.EnqueueJob(ctx, models.SourceEpisode, source3, models.JobAnalyze)
	if err != nil {
		t.Fatal(err)
	}
	seedJobID := ""
	if cardJob3 != nil {
		seedJobID = cardJob3.ID
	}
	if seedJobID == "" {
		if err := s3.DB.QueryRowContext(ctx, `SELECT id FROM processing_jobs WHERE source_id=? LIMIT 1`, source3).Scan(&seedJobID); err != nil {
			t.Fatal(err)
		}
	}
	badVer, err := s3.CreateArtifactVersion(ctx, models.SourceEpisode, source3, store.KindKnowledgeCard, "fake", "m", "1", seedJobID, "not-json")
	if err != nil {
		t.Fatal(err)
	}
	if err := s3.SetCurrentVersion(ctx, models.SourceEpisode, source3, store.KindKnowledgeCard, badVer); err != nil {
		t.Fatal(err)
	}
	completeSeedJobs(t, s3)
	w3.bundleFor = func(*models.ProcessingJob) (*provider.ProviderBundle, error) {
		return &provider.ProviderBundle{Narration: &taskNarration{available: true}}, nil
	}
	badJob, err := w3.EnqueueNarrationJob(ctx, models.SourceEpisode, source3, "", "zh")
	if err != nil || badJob == nil {
		t.Fatalf("入队失败: %v %v", badJob, err)
	}
	if err := w3.ProcessOne(ctx); err != nil {
		t.Fatalf("解说任务不应失败: %v", err)
	}
	badExec, err := s3.GetJobExecution(ctx, badJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if badExec.ResultState != models.JobResultComplete {
		t.Fatalf("坏卡片应记为部分失败但任务完成: %+v", badExec)
	}

	// 目录被文件占用：doNarrationJob 在创建目录时显式失败。
	s2, w2 := newTestWorker(t)
	source2 := seedEpisode(t, s2)
	seedCurrentHighlight(t, s2, models.SourceEpisode, source2, twoHighlights())
	completeSeedJobs(t, s2)
	blocked := filepath.Join(t.TempDir(), "blocked-dir")
	if err := os.WriteFile(blocked, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	w2.narrationDir = blocked
	w2.bundleFor = func(*models.ProcessingJob) (*provider.ProviderBundle, error) {
		return &provider.ProviderBundle{Narration: &taskNarration{available: true}}, nil
	}
	failJob, err := w2.EnqueueNarrationJob(ctx, models.SourceEpisode, source2, "", "zh")
	if err != nil || failJob == nil {
		t.Fatalf("入队失败: %v %v", failJob, err)
	}
	_ = w2.ProcessOne(ctx)
	failExec, err := s2.GetJobExecution(ctx, failJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if failExec.ResultState == models.JobResultComplete {
		t.Fatalf("目录不可用应记失败: %+v", failExec)
	}
}

// TestSynthesizeEpisodeSummaryEmptyTextAndVoice 覆盖空卡片文本与空音色分支。
func TestSynthesizeEpisodeSummaryEmptyTextAndVoice(t *testing.T) {
	s, w := newTestWorker(t)
	ctx := context.Background()
	if err := os.MkdirAll(w.narrationDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sourceID := seedEpisode(t, s)
	job, err := s.EnqueueJob(ctx, models.SourceEpisode, sourceID, models.JobAnalyze)
	if err != nil || job == nil {
		t.Fatalf("任务播种失败: %v %v", job, err)
	}
	// 空卡片：标题/摘要/要点都为空 → 不合成，回落到逐段路径。
	ver, err := s.CreateArtifactVersion(ctx, models.SourceEpisode, sourceID, store.KindKnowledgeCard, "fake", "m", "1", job.ID, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentVersion(ctx, models.SourceEpisode, sourceID, store.KindKnowledgeCard, ver); err != nil {
		t.Fatal(err)
	}
	nar := &taskNarration{available: true}
	bundle := &provider.ProviderBundle{Narration: nar}
	procJob := &models.ProcessingJob{ID: job.ID, SourceType: models.SourceEpisode, SourceID: sourceID}
	if called, done, err := w.synthesizeEpisodeSummary(ctx, procJob, bundle, narrationTaskSnapshot{}, "fake", 0, 1); err != nil || called || done {
		t.Fatalf("空卡片应跳过: %v %v %v", called, done, err)
	}

	// 有卡片但快照音色为空：沿用合成结果里的音色。
	ver2, err := s.CreateArtifactVersion(ctx, models.SourceEpisode, sourceID, store.KindKnowledgeCard, "fake", "m", "1", job.ID, `{"title":"标题"}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentVersion(ctx, models.SourceEpisode, sourceID, store.KindKnowledgeCard, ver2); err != nil {
		t.Fatal(err)
	}
	if called, done, err := w.synthesizeEpisodeSummary(ctx, procJob, bundle, narrationTaskSnapshot{}, "fake", 0, 1); err != nil || !called || !done {
		t.Fatalf("空音色应沿用结果音色: %v %v %v", called, done, err)
	}
}
