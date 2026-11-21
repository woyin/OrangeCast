package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

// seedSnipSource 建立一个带真实转录与证据音频的单集，并冻结快照。
// 全部使用测试库与本地假音频，不读取生产数据、不调用外部服务。
func seedSnipSource(t *testing.T, srv *Server) (string, *models.SourceSnapshot) {
	t.Helper()
	ctx := t.Context()
	pod, err := srv.store.CreatePodcast(ctx, "https://snip.example/feed.xml", "片段播客", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = srv.store.MergeEpisodes(ctx, pod.ID, []models.Episode{{
		GUID: "snip-ep", Title: "片段单集", AudioURL: "https://snip.example/1.mp3",
	}}); err != nil {
		t.Fatal(err)
	}
	eps, err := srv.store.ListEpisodes(ctx, pod.ID)
	if err != nil || len(eps) != 1 {
		t.Fatalf("单集夹具: %v %v", eps, err)
	}
	epID := eps[0].ID
	if err = os.MkdirAll(srv.cfg.EvidenceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(srv.cfg.EvidenceDir, "snip.mp3"), []byte("fake-mp3"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err = srv.store.UpsertEvidenceAudio(ctx, models.SourceEpisode, epID, "snip.mp3", "mp3", 8, "sha-snip-source"); err != nil {
		t.Fatal(err)
	}
	job, err := srv.store.EnqueueJob(ctx, models.SourceEpisode, epID, models.JobTranscribe)
	if err != nil {
		t.Fatal(err)
	}
	vt, err := srv.store.CreateArtifactVersion(ctx, models.SourceEpisode, epID, store.KindTranscript, "groq", "whisper", "1", job.ID,
		`{"segments":[`+
			`{"id":"seg-0001","start":0,"end":10,"text":"第一句原文。"},`+
			`{"id":"seg-0002","start":10,"end":20,"text":"第二句原文。"},`+
			`{"id":"seg-0003","start":20,"end":30,"text":"第三句原文。"},`+
			`{"id":"seg-0004","start":30,"end":40,"text":"第四句原文。"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if err = srv.store.SetCurrentVersion(ctx, models.SourceEpisode, epID, store.KindTranscript, vt); err != nil {
		t.Fatal(err)
	}
	snap, err := srv.store.FreezeSourceSnapshot(ctx, models.SourceEpisode, epID)
	if err != nil {
		t.Fatal(err)
	}
	return epID, snap
}

// TestSnipPageShowsFrozenVersionAndCalibration 证明 Snip 页显示冻结版本号与原文回链，
// 并列出可用的 AI 校准入口（尚未执行时不改区间）。
func TestSnipPageShowsFrozenVersionAndCalibration(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "snip-page@example.com", "password123")
	epID, snap := seedSnipSource(t, srv)
	if _, err := srv.store.CreateLearningExcerpt(t.Context(), snap.ID, []string{"seg-0002"}); err != nil {
		t.Fatal(err)
	}
	body := doWithCookie(srv, cookie, http.MethodGet, "/snips").Body.String()
	for _, want := range []string{"第二句原文", "片段单集", "校准"} {
		if !strings.Contains(body, want) {
			t.Errorf("Snip 页应含 %q", want)
		}
	}
	if !strings.Contains(body, "/sources/episode/"+epID+"?t=10.0") {
		t.Errorf("缺少原文回链: %s", body)
	}
}

// TestSnipBoundaryCalibrationUsesExplicitAdoption 用测试桩证明：
// 校准是可选显式动作，建议不改区间，只有 Owner 采用才改；模型编造 ID 不产生建议。
func TestSnipBoundaryCalibrationUsesExplicitAdoption(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "snip-cal@example.com", "password123")
	_, snap := seedSnipSource(t, srv)
	ex, err := srv.store.CreateLearningExcerpt(t.Context(), snap.ID, []string{"seg-0002"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 模型编造 ID：不产生建议，区间不变。
	srv.bundleFor = fakeBundleFor(&fakeQA{result: &provider.QAResult{Answer: "建议 seg-9999", Sources: []provider.Source{{SegmentID: "seg-9999", Content: "编造"}}}}, nil, nil, nil)
	if rec := postForm(t, srv, cookie, "/snips/action", "id="+ex.ID+"&action=calibrate"); rec.Code != http.StatusBadRequest {
		t.Fatalf("编造 ID 应 400，实际 %d：%s", rec.Code, rec.Body.String())
	}
	got, err := srv.store.GetLearningExcerpt(t.Context(), ex.ID)
	if err != nil || len(got.SegmentIDs) != 1 || got.StartSeconds != 10 {
		t.Fatalf("编造建议改动了区间: %+v (%v)", got, err)
	}

	// 2. 模型引用真实相邻候选：产生建议但不改区间。
	srv.bundleFor = fakeBundleFor(&fakeQA{result: &provider.QAResult{
		Answer:  "更完整的边界是 seg-0002 到 seg-0003",
		Sources: []provider.Source{{SegmentID: "seg-0003", Content: "第三句原文。"}},
	}}, nil, nil, nil)
	if rec := postForm(t, srv, cookie, "/snips/action", "id="+ex.ID+"&action=calibrate"); rec.Code != http.StatusSeeOther {
		t.Fatalf("校准应成功，实际 %d：%s", rec.Code, rec.Body.String())
	}
	cals, err := srv.store.ListBoundaryCalibrations(t.Context(), ex.ID, 10)
	if err != nil || len(cals) != 1 || cals[0].Status != "proposed" {
		t.Fatalf("建议未记录: %+v (%v)", cals, err)
	}
	if got, err = srv.store.GetLearningExcerpt(t.Context(), ex.ID); err != nil || got.EndSeconds != 20 {
		t.Fatalf("建议不应改区间: %+v (%v)", got, err)
	}

	// 3. Owner 明确采用：区间改变。
	if rec := postForm(t, srv, cookie, "/snips/action", "id="+ex.ID+"&action=adopt&calibration_id="+cals[0].ID); rec.Code != http.StatusSeeOther {
		t.Fatalf("采用建议应成功，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if got, err = srv.store.GetLearningExcerpt(t.Context(), ex.ID); err != nil || got.EndSeconds != 30 || len(got.SegmentIDs) != 2 {
		t.Fatalf("采用后区间应为 10–30: %+v (%v)", got, err)
	}

	// 4. 来源原音被替换后，新的建议不能再被采用。
	second, err := srv.store.CreateLearningExcerpt(t.Context(), snap.ID, []string{"seg-0001"})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := srv.store.CreateBoundaryCalibration(t.Context(), store.BoundaryCalibrationCommand{
		ExcerptID: second.ID, ProposedSegments: []string{"seg-0001", "seg-0002"},
		Provider: "fake-qa", Model: "fake-model",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = srv.store.UpsertEvidenceAudio(t.Context(), models.SourceEpisode, second.SourceID, "new.mp3", "mp3", 8, "replaced"); err != nil {
		t.Fatal(err)
	}
	if rec := postForm(t, srv, cookie, "/snips/action", "id="+second.ID+"&action=adopt&calibration_id="+pending.ID); rec.Code != http.StatusConflict {
		t.Fatalf("来源撤回后应采用失败，实际 %d：%s", rec.Code, rec.Body.String())
	}
}

// TestSnipClipReusesCacheAndValidates 证明独立原音试听/下载复用切片缓存，
// 第二次请求不再调用转码，且版本失效时显式拒绝。
func TestSnipClipReusesCacheAndValidates(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "snip-clip@example.com", "password123")
	_, snap := seedSnipSource(t, srv)
	ex, err := srv.store.CreateLearningExcerpt(t.Context(), snap.ID, []string{"seg-0002"})
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	marker := filepath.Join(binDir, "calls.log")
	script := "#!/bin/sh\necho x >> " + marker + "\nfor last; do :; done\nprintf 'mp3clip' > \"$last\"\n"
	if err = os.WriteFile(filepath.Join(binDir, "ffmpeg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	for i := 0; i < 2; i++ {
		rec := doWithCookie(srv, cookie, http.MethodGet, "/api/clip/excerpt/"+ex.ID)
		if rec.Code != http.StatusOK || rec.Body.String() != "mp3clip" {
			t.Fatalf("第 %d 次切片: code=%d body=%q", i+1, rec.Code, rec.Body.String())
		}
	}
	calls, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(calls), "x"); n != 1 {
		t.Fatalf("切片缓存未复用，转码调用 %d 次", n)
	}
	// 原音身份变化后，独立试听必须拒绝而不是返回旧切片。
	if err = srv.store.UpsertEvidenceAudio(t.Context(), models.SourceEpisode, ex.SourceID, "new.mp3", "mp3", 8, "changed"); err != nil {
		t.Fatal(err)
	}
	if rec := doWithCookie(srv, cookie, http.MethodGet, "/api/clip/excerpt/"+ex.ID); rec.Code != http.StatusConflict {
		t.Fatalf("原音变更后应 409，实际 %d", rec.Code)
	}
}

// TestPracticeQuestionEnrollDoesNotTouchWeeklyBatches 证明练习题为每日回顾入榜时
// 不改动每周生成批次与既有暂停状态。
func TestPracticeQuestionEnrollDoesNotTouchWeeklyBatches(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "snip-enroll@example.com", "password123")
	ctx := context.Background()
	epID, snap := seedSnipSource(t, srv)
	vt, err := srv.store.GetCurrentVersion(ctx, models.SourceEpisode, epID, store.KindTranscript)
	if err != nil {
		t.Fatal(err)
	}
	// 复用 seedSnipSource 已建立的转录任务身份（同一单集只允许一条活跃任务）。
	var jobID string
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT id FROM processing_jobs WHERE source_type='episode' AND source_id=? ORDER BY created_at DESC LIMIT 1`, epID).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	_, err = srv.store.ReplaceReviewQuestions(ctx, models.SourceEpisode, epID, "片段单集", vt.Version,
		[]provider.PracticeItem{{Question: "第三句讲了什么？", AnswerHint: "回忆第三句", Citations: []string{"seg-0003"}}},
		[]provider.Segment{{ID: "seg-0003", Start: 20, End: 30, Text: "第三句原文。"}}, "groq", "gpt", jobID)
	if err != nil {
		t.Fatal(err)
	}
	qs, err := srv.store.ListReviewQuestions(ctx, models.SourceEpisode, epID)
	if err != nil || len(qs) != 1 {
		t.Fatalf("练习题夹具: %+v (%v)", qs, err)
	}
	before := reviewBatchCount(t, srv)
	if rec := postForm(t, srv, cookie, "/practice/action", "action=enroll_review&question_id="+qs[0].ID); rec.Code != http.StatusSeeOther {
		t.Fatalf("入榜应成功，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if rec := postForm(t, srv, cookie, "/practice/action", "action=enroll_review&question_id="+qs[0].ID); rec.Code != http.StatusSeeOther {
		t.Fatalf("重复入榜应成功，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if after := reviewBatchCount(t, srv); after != before+1 {
		t.Fatalf("入榜应只新增一条本地批次: before=%d after=%d", before, after)
	}
	var items int
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM learning_review_items i JOIN learning_review_batches b ON b.id=i.batch_id WHERE b.week_key=?`, "enrolled:practice:"+qs[0].ID).Scan(&items); err != nil || items != 1 {
		t.Fatalf("重复入榜产生重复列表项: %d (%v)", items, err)
	}
	// 片段入榜同样只新增本地批次，不改动每周生成批次。
	ex, err := srv.store.CreateLearningExcerpt(ctx, snap.ID, []string{"seg-0001"})
	if err != nil {
		t.Fatal(err)
	}
	before = reviewBatchCount(t, srv)
	if rec := postForm(t, srv, cookie, "/snips/action", "id="+ex.ID+"&action=enroll_review"); rec.Code != http.StatusSeeOther {
		t.Fatalf("片段入榜应成功，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if rec := postForm(t, srv, cookie, "/snips/action", "id="+ex.ID+"&action=enroll_review"); rec.Code != http.StatusSeeOther {
		t.Fatalf("片段重复入榜应成功，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if after := reviewBatchCount(t, srv); after != before+1 {
		t.Fatalf("片段入榜应只新增一条本地批次: before=%d after=%d", before, after)
	}
	// 每周生成批次仍然只有练习题的入榜批次与片段入榜批次，没有混入每周题目。
	var weekly int
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM learning_review_batches WHERE week_key NOT LIKE 'enrolled:%'`).Scan(&weekly); err != nil || weekly != 0 {
		t.Fatalf("入榜不应产生每周批次: %d (%v)", weekly, err)
	}
}

func reviewBatchCount(t *testing.T, srv *Server) int {
	t.Helper()
	var n int
	if err := srv.store.DB.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM learning_review_batches`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
