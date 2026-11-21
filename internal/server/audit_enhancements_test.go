package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/notesync"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

func TestAuditEnhancements_EndToEnd(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "audit-e2e@example.com", "password123")
	ctx := t.Context()

	// 1. PWA Manifest 与静态图标、离线力导向图谱脚本均可访问
	for _, path := range []string{"/manifest.webmanifest", "/static/icon-192.png", "/static/icon-512.png", "/static/apple-touch-icon.png", "/static/force-graph.js"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s want 200, got %d", path, rec.Code)
		}
	}

	// 2. 播客发现接口（注入 discoverPodcasts）
	srv.discoverPodcasts = func(ctx context.Context, q string) ([]PodcastDiscoveryItem, error) {
		return []PodcastDiscoveryItem{{Title: "知行小酒馆", Author: "有知有行", FeedURL: "https://feed.example.com/zx.xml"}}, nil
	}
	discRec := doWithCookie(srv, cookie, http.MethodGet, "/api/podcasts/discover?q=知行")
	if discRec.Code != http.StatusOK || !strings.Contains(discRec.Body.String(), "知行小酒馆") {
		t.Fatalf("discover: code=%d body=%s", discRec.Code, discRec.Body.String())
	}

	// 3. 创建带 Shownotes 时间轴章节、说话人标签、译文、Snip 与练习题的单集
	pod, err := srv.store.CreatePodcast(ctx, "https://audit.example/feed.xml", "知行播客", "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = srv.store.MergeEpisodes(ctx, pod.ID, []models.Episode{{
		GUID:        "ep-audit-1",
		Title:       "长期主义与系统思维",
		Description: "<p>本期推荐《反脆弱》<br/>00:00 开场<br/>05:20 核心讨论</p>",
		AudioURL:    "https://audit.example/ep1.mp3",
		Chapters:    []models.ShownotesChapter{{Title: "开场", StartSeconds: 0}, {Title: "核心讨论", StartSeconds: 320}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	eps, _ := srv.store.ListEpisodes(ctx, pod.ID)
	epID := eps[0].ID

	// 落盘最小证据音频
	if err := os.MkdirAll(srv.cfg.EvidenceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	audioPath := filepath.Join(srv.cfg.EvidenceDir, "audit.mp3")
	if err := os.WriteFile(audioPath, []byte("fake-mp3"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.UpsertEvidenceAudio(ctx, models.SourceEpisode, epID, "audit.mp3", "mp3", 8, "sha-audit-1"); err != nil {
		t.Fatal(err)
	}
	job, _ := srv.store.EnqueueJob(ctx, models.SourceEpisode, epID, models.JobTranscribe)
	trPayload := `{"language":"en","text":"Hello world. Second sentence. Third sentence.","segments":[{"id":"seg-0001","start":0,"end":5,"text":"Hello world.","speaker":"SPEAKER_00"},{"id":"seg-0002","start":5,"end":12,"text":"Second sentence.","speaker":"SPEAKER_00"},{"id":"seg-0003","start":12,"end":20,"text":"Third sentence.","speaker":"SPEAKER_01"}]}`
	vt, err := srv.store.CreateArtifactVersion(ctx, models.SourceEpisode, epID, store.KindTranscript, "groq", "whisper", "1", job.ID, trPayload)
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.store.SetCurrentVersion(ctx, models.SourceEpisode, epID, store.KindTranscript, vt)

	cardPayload := `{"title":"长期主义","summary":{"text":"摘要","citations":["seg-0001"]},"keyPoints":[{"content":"要点","description":"说明","citations":["seg-0001"]}],"chapters":[{"title":"第一章","gist":"概述","citations":["seg-0001"]}],"quotes":[{"text":"Hello world.","citations":["seg-0001"]}],"mentions":[{"name":"《反脆弱》","kind":"book","note":"塔勒布著作","citations":["seg-0002"]}],"tags":["思维"]}`
	vc, err := srv.store.CreateArtifactVersion(ctx, models.SourceEpisode, epID, store.KindKnowledgeCard, "groq", "gpt", "1", job.ID, cardPayload)
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.store.SetCurrentVersion(ctx, models.SourceEpisode, epID, store.KindKnowledgeCard, vc)
	_ = srv.store.UpdateEpisodeStatus(ctx, epID, models.StatusProcessed)

	// 写入对齐译文
	segs := []provider.Segment{
		{ID: "seg-0001", Start: 0, End: 5, Text: "Hello world.", Speaker: "SPEAKER_00"},
		{ID: "seg-0002", Start: 5, End: 12, Text: "Second sentence.", Speaker: "SPEAKER_00"},
		{ID: "seg-0003", Start: 12, End: 20, Text: "Third sentence.", Speaker: "SPEAKER_01"},
	}
	_, _ = srv.store.ReplaceSegmentTranslations(ctx, models.SourceEpisode, epID, vt, "zh", []provider.TranslatedSegment{
		{ID: "seg-0001", Text: "你好，世界。"},
		{ID: "seg-0002", Text: "第二句话。"},
	}, segs, "groq", "gpt", job.ID)

	// 说话人确认映射 POST
	spkRec := postForm(t, srv, cookie, "/api/speaker-mapping",
		"source_type=episode&source_id="+epID+"&transcript_version=1&speaker_label=SPEAKER_00&confirmed_name=张潇雨")
	if spkRec.Code != http.StatusSeeOther {
		t.Fatalf("speaker mapping status=%d body=%s", spkRec.Code, spkRec.Body.String())
	}

	// 检查详情页包含 Shownotes、双语译文、说话人映射姓名、提及物与音频增强控件
	detailRec := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/"+epID)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("detail status=%d", detailRec.Code)
	}
	detailBody := detailRec.Body.String()
	for _, want := range []string{"节目原始简介（Shownotes", "你好，世界。", "张潇雨（SPEAKER_00）", "《反脆弱》", "player-vocal-boost", "player-skip-silence", "player-snip"} {
		if !strings.Contains(detailBody, want) {
			t.Errorf("详情页缺少 %q", want)
		}
	}

	// 4. Snip 增改边界、备注标签、加入每日回顾、可写素材候选与删除
	snap, err := srv.store.FreezeSourceSnapshot(ctx, models.SourceEpisode, epID)
	if err != nil {
		t.Fatal(err)
	}
	ex, err := srv.store.CreateLearningExcerpt(ctx, snap.ID, []string{"seg-0002"})
	if err != nil {
		t.Fatal(err)
	}

	// PATCH 调整窗口与备注（JSON API）
	patchRec := queueJSONRequest(t, srv, cookie, http.MethodPatch, "/api/learning-excerpts", `{"id":"`+ex.ID+`","action":"expand_end"}`, true)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH excerpt: %d %s", patchRec.Code, patchRec.Body.String())
	}
	var patched models.LearningExcerpt
	_ = json.Unmarshal(patchRec.Body.Bytes(), &patched)
	if len(patched.SegmentIDs) != 2 {
		t.Errorf("expand_end want 2 segments, got %+v", patched.SegmentIDs)
	}

	// 表单动作：保存备注标签 + 加入回顾 + 提升候选
	if rec := postForm(t, srv, cookie, "/snips/action", "id="+ex.ID+"&action=meta&note=核心片段&tags=思维,复利"); rec.Code != http.StatusSeeOther {
		t.Fatalf("snip meta: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postForm(t, srv, cookie, "/snips/action", "id="+ex.ID+"&action=enroll_review"); rec.Code != http.StatusSeeOther {
		t.Fatalf("snip enroll: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postForm(t, srv, cookie, "/snips/action", "id="+ex.ID+"&action=promote_candidate&content=核心片段观点"); rec.Code != http.StatusSeeOther {
		t.Fatalf("snip promote: %d %s", rec.Code, rec.Body.String())
	}
	snipsPage := doWithCookie(srv, cookie, http.MethodGet, "/snips?tag=思维")
	if snipsPage.Code != http.StatusOK || !strings.Contains(snipsPage.Body.String(), "核心片段") {
		t.Fatalf("snips filter page: %d", snipsPage.Code)
	}

	// 5. Notion 导出与 Markdown 下载（包含 Snip 与实名说话人）
	notionTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"n1","url":"https://notion.so/n1"}`))
	}))
	defer notionTS.Close()
	srv.notion = &notesync.Notion{Token: "tok", DatabaseID: "db1", Endpoint: notionTS.URL}
	expNotion := postForm(t, srv, cookie, "/sources/episode/"+epID+"/export/notion", "")
	if expNotion.Code != http.StatusSeeOther || !strings.Contains(expNotion.Header().Get("Location"), "export_ok=1") {
		t.Fatalf("notion export failed: code=%d loc=%s", expNotion.Code, expNotion.Header().Get("Location"))
	}

	mdRec := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/"+epID+"/download")
	if mdRec.Code != http.StatusOK || !strings.Contains(mdRec.Body.String(), "随听片段（Snip）") || !strings.Contains(mdRec.Body.String(), "《反脆弱》") {
		t.Fatalf("markdown missing snip/mention:\n%s", mdRec.Body.String())
	}

	// 导出 Snip 音频片段（使用伪造 ffmpeg）
	binDir := t.TempDir()
	script := "#!/bin/sh\nfor last; do :; done\nprintf 'mp3clip' > \"$last\"\n"
	_ = os.WriteFile(filepath.Join(binDir, "ffmpeg"), []byte(script), 0o755)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	clipRec := doWithCookie(srv, cookie, http.MethodGet, "/api/clip/excerpt/"+ex.ID)
	if clipRec.Code != http.StatusOK || clipRec.Body.String() != "mp3clip" {
		t.Fatalf("excerpt clip: code=%d body=%q", clipRec.Code, clipRec.Body.String())
	}

	// 删除 Snip（JSON DELETE API）
	delRec := queueJSONRequest(t, srv, cookie, http.MethodDelete, "/api/learning-excerpts?id="+ex.ID, "", true)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE excerpt: %d %s", delRec.Code, delRec.Body.String())
	}
}

func TestDiscoverPodcastsWith_AndEdgeHandlers(t *testing.T) {
	ctx := t.Context()

	// 用本地响应验证小宇宙单集、RSS 链接和公开目录的解析。
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/episode/abc":
			_, _ = w.Write([]byte(`<html><head><title>测试单集</title><script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"episode":{"eid":"abc","title":"测试单集"}}}}</script></head></html>`))
		case "/podpage":
			_, _ = w.Write([]byte(`<html><head><title>测试播客主页</title><link rel="alternate" type="application/rss+xml" href="https://feed.example.com/rss.xml"></head></html>`))
		case "/podtitle":
			_, _ = w.Write([]byte(`<html><head><title>商业就是这样 - 小宇宙 - 听播客，上小宇宙</title></head></html>`))
		case "/search":
			_, _ = w.Write([]byte(`{"results":[{"collectionName":"商业就是这样","artistName":"有知有行","feedUrl":"https://feed.example.com/biz.xml","artworkUrl100":"https://img.example.com/1.jpg"},{"collectionName":"空源","feedUrl":""}]}`))
		default:
			http.Error(w, "boom", http.StatusBadGateway)
		}
	}))
	defer ts.Close()

	episodeURL := ts.URL + "/episode/abc"
	items, err := discoverPodcastsWith(ctx, episodeURL, ts.Client(), ts.URL+"/search", nil)
	if err != nil || len(items) != 1 || items[0].EpisodeLink != episodeURL || items[0].FeedURL != "" {
		t.Fatalf("xiaoyuzhou episode: %+v %v", items, err)
	}

	rssItems, err := discoverPodcastsWith(ctx, ts.URL+"/podpage", http.DefaultClient, ts.URL+"/search", nil)
	if err != nil || len(rssItems) != 1 || rssItems[0].FeedURL != "https://feed.example.com/rss.xml" {
		t.Fatalf("rss link parse: %+v %v", rssItems, err)
	}
	dirItems, err := discoverPodcastsWith(ctx, ts.URL+"/podtitle", http.DefaultClient, ts.URL+"/search", nil)
	if err != nil || len(dirItems) != 1 || dirItems[0].Title != "商业就是这样" {
		t.Fatalf("title fallback + search: %+v %v", dirItems, err)
	}
	if _, err := discoverPodcastsWith(ctx, "bad", http.DefaultClient, ts.URL+"/fail", nil); err == nil {
		t.Error("502 search should error")
	}
	if empty, err := discoverPodcastsWith(ctx, "   ", http.DefaultClient, ts.URL+"/search", nil); err != nil || empty != nil {
		t.Errorf("empty query: %+v %v", empty, err)
	}

	// 3. 路由边界分支覆盖（方法不允许、缺参、练习问题加入回顾、缓存命中）
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "edges-audit@example.com", "password123")

	if rec := doWithCookie(srv, cookie, http.MethodPost, "/manifest.webmanifest"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("manifest POST code=%d", rec.Code)
	}
	if rec := doWithCookie(srv, cookie, http.MethodGet, "/api/podcasts/discover"); rec.Code != http.StatusBadRequest {
		t.Errorf("discover empty q code=%d", rec.Code)
	}
	if rec := postForm(t, srv, cookie, "/api/podcasts/discover?q=a", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("discover POST code=%d", rec.Code)
	}
	if rec := postForm(t, srv, cookie, "/api/speaker-mapping", "source_type=bad"); rec.Code != http.StatusBadRequest {
		t.Errorf("speaker mapping invalid code=%d", rec.Code)
	}
	if rec := postForm(t, srv, cookie, "/review/enroll", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("review enroll empty code=%d", rec.Code)
	}
	if rec := postForm(t, srv, cookie, "/snips/action", "id=missing&action=unknown"); rec.Code != http.StatusBadRequest {
		t.Errorf("snip unknown action code=%d", rec.Code)
	}
	if rec := doWithCookie(srv, cookie, http.MethodGet, "/api/clip/excerpt/missing"); rec.Code != http.StatusNotFound {
		t.Errorf("excerpt clip missing code=%d", rec.Code)
	}
	if rec := doWithCookie(srv, cookie, http.MethodGet, "/api/clip/excerpt/x?format=ogg"); rec.Code != http.StatusBadRequest {
		t.Errorf("excerpt clip bad format code=%d", rec.Code)
	}

	// 练习问题 enroll_review 分支
	pod, _ := srv.store.CreatePodcast(ctx, "https://edge.example/f.xml", "EdgePod", "", "")
	_, _ = srv.store.MergeEpisodes(ctx, pod.ID, []models.Episode{{GUID: "g-edge", Title: "EdgeEp", AudioURL: "https://edge.example/1.mp3"}})
	eps, _ := srv.store.ListEpisodes(ctx, pod.ID)
	epID := eps[0].ID
	_ = os.MkdirAll(srv.cfg.EvidenceDir, 0o755)
	_ = os.WriteFile(filepath.Join(srv.cfg.EvidenceDir, "e.mp3"), []byte("mp3"), 0o644)
	_ = srv.store.UpsertEvidenceAudio(ctx, models.SourceEpisode, epID, "e.mp3", "mp3", 3, "sha-edge")
	job, _ := srv.store.EnqueueJob(ctx, models.SourceEpisode, epID, models.JobTranscribe)
	vt, _ := srv.store.CreateArtifactVersion(ctx, models.SourceEpisode, epID, store.KindTranscript, "groq", "w", "1", job.ID,
		`{"segments":[{"id":"seg-0001","start":2,"end":4,"text":"原文内容"}]}`)
	_ = srv.store.SetCurrentVersion(ctx, models.SourceEpisode, epID, store.KindTranscript, vt)
	_, _ = srv.store.ReplaceReviewQuestions(ctx, models.SourceEpisode, epID, "EdgeEp", vt, []provider.PracticeItem{
		{Question: "什么是原文内容？", AnswerHint: "回想第一句", Citations: []string{"seg-0001"}},
	}, []provider.Segment{{ID: "seg-0001", Start: 2, End: 4, Text: "原文内容"}}, "groq", "gpt", job.ID)
	qs, _ := srv.store.ListReviewQuestions(ctx, models.SourceEpisode, epID)
	if len(qs) != 1 {
		t.Fatalf("expected 1 review question, got %d", len(qs))
	}
	original, err := srv.store.FreezeSourceSnapshot(ctx, models.SourceEpisode, epID)
	if err != nil {
		t.Fatal(err)
	}
	current, err := srv.store.CreateArtifactVersion(ctx, models.SourceEpisode, epID, store.KindTranscript, "groq", "w", "1", job.ID,
		`{"segments":[{"id":"seg-0001","start":15,"end":21,"text":"新转录使用相同句子 ID"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SetCurrentVersion(ctx, models.SourceEpisode, epID, store.KindTranscript, current); err != nil {
		t.Fatal(err)
	}
	enRec := postForm(t, srv, cookie, "/practice/action", "action=enroll_review&question_id="+qs[0].ID+"&redirect=/sources/episode/"+epID)
	if enRec.Code != http.StatusSeeOther || !strings.Contains(enRec.Header().Get("Location"), "enrolled=1") {
		t.Fatalf("practice enroll_review: code=%d loc=%s", enRec.Code, enRec.Header().Get("Location"))
	}
	var input string
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT input_json FROM learning_review_batches WHERE week_key=?`, "enrolled:practice:"+qs[0].ID).Scan(&input); err != nil {
		t.Fatal(err)
	}
	var enrollment provider.KnowledgeArticleRequest
	if err := json.Unmarshal([]byte(input), &enrollment); err != nil || len(enrollment.Materials) != 1 {
		t.Fatalf("practice enrollment is not a frozen item: %v %s", err, input)
	}
	if m := enrollment.Materials[0]; m.SnapshotID != original.ID || m.Version != vt || m.Position != 2 || m.Content != "原文内容" {
		t.Fatalf("practice evidence changed: %+v", m)
	}
	returnPath := "/sources/episode/" + epID + "?view=transcript&enrolled=0#seg-0001"
	enroll := func(destination string) *httptest.ResponseRecorder {
		return postForm(t, srv, cookie, "/review/enroll", url.Values{"question_id": {qs[0].ID}, "redirect": {destination}}.Encode())
	}
	if rec := enroll(returnPath); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/sources/episode/"+epID+"?enrolled=1&view=transcript#seg-0001" {
		t.Errorf("source enroll: code=%d loc=%s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := enroll(`/\outside.invalid`); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/practice?enrolled=1" {
		t.Errorf("invalid return: code=%d loc=%s", rec.Code, rec.Header().Get("Location"))
	}
}
