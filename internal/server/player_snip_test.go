package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

// seedPlayableEpisode 建一集带证据音频、转录稿与知识卡片的可播放来源。
func seedPlayableEpisode(t *testing.T, srv *Server) string {
	t.Helper()
	ctx := t.Context()
	pod, err := srv.store.CreatePodcast(ctx, "https://player-extras.test/feed", "播放器节目", "", "https://img.test/cover.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.MergeEpisodes(ctx, pod.ID, []models.Episode{{
		GUID:     "https://player-extras.test/ep/1",
		Title:    "带章节的单集",
		AudioURL: "https://media.test/a.mp3",
		Chapters: []models.ShownotesChapter{{Title: "原厂开场", StartSeconds: 0}},
	}}); err != nil {
		t.Fatal(err)
	}
	eps, _ := srv.store.ListEpisodes(ctx, pod.ID)
	epID := eps[0].ID
	if err := writeEvidenceFile(t, srv, epID); err != nil {
		t.Fatal(err)
	}
	job, err := srv.store.EnqueueJob(ctx, models.SourceEpisode, epID, models.JobTranscribe)
	if err != nil {
		t.Fatal(err)
	}
	payload := `{"segments":[{"id":"seg-0001","start":0,"end":5,"text":"First line."},{"id":"seg-0002","start":5,"end":10,"text":"Second line."},{"id":"seg-0003","start":10,"end":15,"text":"Third line."}]}`
	vt, err := srv.store.CreateArtifactVersion(ctx, models.SourceEpisode, epID, store.KindTranscript, "groq", "whisper", "1", job.ID, payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SetCurrentVersion(ctx, models.SourceEpisode, epID, store.KindTranscript, vt); err != nil {
		t.Fatal(err)
	}
	card := `{"title":"章节","summary":{"text":"摘要","citations":["seg-0001"]},"chapters":[{"title":"AI 第一章","gist":"概述","citations":["seg-0001"]}],"keyPoints":[],"quotes":[],"mentions":[{"name":"从第 0 秒提到的人","kind":"person","note":"","citations":["seg-0001"]}],"tags":[]}`
	vc, err := srv.store.CreateArtifactVersion(ctx, models.SourceEpisode, epID, store.KindKnowledgeCard, "groq", "gpt", "1", job.ID, card)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SetCurrentVersion(ctx, models.SourceEpisode, epID, store.KindKnowledgeCard, vc); err != nil {
		t.Fatal(err)
	}
	_ = srv.store.UpdateEpisodeStatus(ctx, epID, models.StatusProcessed)
	return epID
}

func writeEvidenceFile(t *testing.T, srv *Server, epID string) error {
	t.Helper()
	if err := os.MkdirAll(srv.cfg.EvidenceDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(srv.cfg.EvidenceDir, "player-extras.mp3"), []byte("fake-mp3"), 0o644); err != nil {
		return err
	}
	return srv.store.UpsertEvidenceAudio(t.Context(), models.SourceEpisode, epID, "player-extras.mp3", "mp3", 8, "sha-player-extras")
}

// TestSourceDetail_SeparatesPlayedSourceAndTracksMarkers 检查：
// 本页来源与正在播放的来源分开显示；进度轨道刻度带上节目原厂章节、AI 章节与笔记位置；
// 0 秒的提及物仍可回原文；封面与原始链接来自元数据。
func TestSourceDetail_SeparatesPlayedSourceAndTracksMarkers(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "player-extras@example.com", "password123")
	epID := seedPlayableEpisode(t, srv)

	snap, err := srv.store.FreezeSourceSnapshot(t.Context(), models.SourceEpisode, epID)
	if err != nil {
		t.Fatal(err)
	}
	anchor := `{"snapshot_id":"` + snap.ID + `","version":1,"position":7.5,"segment_ids":["seg-0002"]}`
	if _, err := srv.store.CreateOwnerNote(t.Context(), models.OwnerNote{SourceType: string(models.SourceEpisode), SourceID: epID, Kind: "source_note", Content: "这条笔记在 7.5 秒", CitationsJSON: `["seg-0002"]`, AnchorJSON: anchor}); err != nil {
		t.Fatal(err)
	}

	rec := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/"+epID)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`id="player-playing-source"`,
		`data-chapter-kind="ai"`,
		`data-chapter-kind="shownotes"`,
		`class="mention" data-start="0"`,
		"https://img.test/cover.jpg",
		"https://player-extras.test/ep/1",
		"7.5",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("详情页缺少 %q", want)
		}
	}
	// 章节不能互相顶替：知识卡片有章节时，原厂章节仍然要出现。
	if !strings.Contains(body, "节目时间轴") {
		t.Error("有 AI 章节时仍应显示节目原厂时间轴")
	}
}

// TestMaterialCandidate_RequiresEvidence 学习候选必须挂原文证据：
// 空引用被拒绝（避免把个人理解当成原证据），有引用时按引用片段创建。
func TestMaterialCandidate_RequiresEvidence(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "player-candidate@example.com", "password123")
	epID := seedPlayableEpisode(t, srv)

	rec := postForm(t, srv, cookie, "/api/material-candidates", "source_type=episode&source_id="+epID+"&content=没有证据的观点&citations_json=%5B%5D")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("空引用应被拒绝，状态码 %d：%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "至少一段原文证据") {
		t.Errorf("拒绝原因应说明缺少证据：%s", rec.Body.String())
	}
	rec = postForm(t, srv, cookie, "/api/material-candidates", "source_type=episode&source_id="+epID+"&content=有证据的观点&citations_json=%5B%22seg-0002%22%5D")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("带引用应创建成功，状态码 %d：%s", rec.Code, rec.Body.String())
	}
	candidates, err := srv.store.ListMaterialCandidates(t.Context(), models.SourceEpisode, epID)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("候选数量 %d %v", len(candidates), err)
	}
	if !strings.Contains(candidates[0].CitationsJSON, "seg-0002") {
		t.Errorf("引用应保存为 seg-0002：%q", candidates[0].CitationsJSON)
	}
}

// TestSourceDetail_ShowsMissingTranslationNotice 当前转录版本缺译时保留原文并说明。
func TestSourceDetail_ShowsMissingTranslationNotice(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "player-trans@example.com", "password123")
	epID := seedPlayableEpisode(t, srv)
	version, err := srv.store.GetCurrentVersion(t.Context(), models.SourceEpisode, epID, store.KindTranscript)
	if err != nil {
		t.Fatal(err)
	}
	segs := []provider.Segment{
		{ID: "seg-0001", Start: 0, End: 5, Text: "First line."},
		{ID: "seg-0002", Start: 5, End: 10, Text: "Second line."},
		{ID: "seg-0003", Start: 10, End: 15, Text: "Third line."},
	}
	if _, err := srv.store.ReplaceSegmentTranslations(t.Context(), models.SourceEpisode, epID, version.Version, "zh",
		[]provider.TranslatedSegment{{ID: "seg-0001", Text: "第一句。"}}, segs, "groq", "gpt", ""); err != nil {
		t.Fatal(err)
	}
	rec := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/"+epID)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "第一句。") {
		t.Error("已有译文应显示")
	}
	if !strings.Contains(body, "本段尚无译文") {
		t.Error("缺译段落应保留原文并说明")
	}
	if !strings.Contains(body, "/translation?lang=zh") {
		t.Error("译文页入口必须可达")
	}
}
