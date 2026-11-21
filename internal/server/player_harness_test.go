package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

// TestPlayerBrowserHarness 是 player 角色的本地浏览器验收夹具：临时数据目录、
// 假供应商、真实模板与静态资源，不接触真实库，也不调用付费模型。
// 默认跳过；设置 CWP_PLAYER_BROWSER=1 才启动。
func TestPlayerBrowserHarness(t *testing.T) {
	if os.Getenv("CWP_PLAYER_BROWSER") != "1" {
		t.Skip("set CWP_PLAYER_BROWSER=1 to start the player browser harness")
	}
	srv := newTestServer(t)
	if err := os.MkdirAll(srv.cfg.EvidenceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	session := claimOwnerAndLogin(t, srv, "player-harness@example.com", "password123")
	sourceID, segments := seedPlayerHarnessSource(t, srv, session)

	addr := os.Getenv("CWP_PLAYER_ADDR")
	if addr == "" {
		addr = "127.0.0.1:18095"
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen %s: %v", addr, err)
	}
	httpServer := &http.Server{Handler: srv.Router(), ReadHeaderTimeout: 5 * time.Second}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.Serve(listener) }()
	payload, _ := json.Marshal(map[string]any{
		"url": "http://" + listener.Addr().String(), "email": "player-harness@example.com",
		"password": "password123", "source_id": sourceID, "segments": segments,
		"data_dir": srv.cfg.DataDir,
	})
	fmt.Printf("PLAYER_HARNESS_READY=%s\n", payload)
	stopFile := filepath.Join(srv.cfg.DataDir, "player-harness.stop")
	for {
		select {
		case err := <-serveErr:
			if err != nil && err != http.ErrServerClosed {
				t.Fatalf("player harness: %v", err)
			}
			return
		case <-time.After(200 * time.Millisecond):
			if _, err := os.Stat(stopFile); err == nil {
				_ = httpServer.Close()
				return
			}
		}
	}
}

// playerHarnessTranscriber 返回 5 句连续转录，覆盖 0–30 秒。
type playerHarnessTranscriber struct{}

func (playerHarnessTranscriber) Name() string { return "player-harness-transcriber" }

func (playerHarnessTranscriber) Transcribe(string) (*provider.TranscriptResult, error) {
	return &provider.TranscriptResult{
		Language: "zh", Text: "第一句原文。第二句原文。第三句原文。第四句原文。第五句原文。",
		Segments: []provider.Segment{
			{ID: "seg-0001", Start: 0, End: 5, Text: "第一句原文。"},
			{ID: "seg-0002", Start: 5, End: 11, Text: "第二句原文。"},
			{ID: "seg-0003", Start: 11, End: 17, Text: "第三句原文。"},
			{ID: "seg-0004", Start: 17, End: 23, Text: "第四句原文。"},
			{ID: "seg-0005", Start: 23, End: 29, Text: "第五句原文。"},
		},
		Model: "player-harness-transcriber",
	}, nil
}

// seedPlayerHarnessSource 生成可播放、有转录、有原厂章节与笔记的来源。
func seedPlayerHarnessSource(t *testing.T, srv *Server, session *http.Cookie) (string, []string) {
	t.Helper()
	ctx := t.Context()
	pod, err := srv.store.CreatePodcast(ctx, "https://player-harness.test/feed", "播放器验收节目", "", "https://img.test/cover.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.MergeEpisodes(ctx, pod.ID, []models.Episode{{
		GUID: "https://player-harness.test/ep/1", Title: "真实播放条件", AudioURL: "https://media.test/harness.mp3",
		Chapters: []models.ShownotesChapter{{Title: "原厂开场", StartSeconds: 0}},
	}}); err != nil {
		t.Fatal(err)
	}
	eps, _ := srv.store.ListEpisodes(ctx, pod.ID)
	epID := eps[0].ID
	raw := filepath.Join(srv.cfg.DataDir, "player-harness.wav")
	if err := writeBrowserAcceptanceWAV(raw, 30); err != nil {
		t.Fatal(err)
	}
	bundle := journeyLearningBundle()
	// 多句转录：浏览器里可以验证“选中多句存片段”与逐句高亮。
	bundle.Transcription = playerHarnessTranscriber{}
	srv.worker.WithBundleResolver(func(*models.ProcessingJob) (*provider.ProviderBundle, error) {
		return bundle, nil
	}).WithRawAudioResolver(func(ctx context.Context, job *models.ProcessingJob) (string, func(), error) {
		return raw, func() {}, nil
	})
	if rec := postForm(t, srv, session, "/api/process", "source_type=episode&source_id="+epID); rec.Code != http.StatusSeeOther {
		t.Fatalf("process: %d %s", rec.Code, rec.Body.String())
	}
	drainJourneyJobs(t, srv, 16)
	// 知识卡片：两个 AI 章节 + 0 秒提及物，用于进度轨道刻度与提及跳转。
	card := `{"title":"真实播放条件","summary":{"text":"摘要","citations":["seg-0001"]},"chapters":[{"title":"开场","gist":"引入","citations":["seg-0001"]},{"title":"中段","gist":"展开","citations":["seg-0003"]}],"keyPoints":[{"content":"要点","description":"说明","citations":["seg-0002"]}],"quotes":[{"text":"第三句原文。","citations":["seg-0003"]}],"mentions":[{"name":"从 0 秒提到的人","kind":"person","note":"","citations":["seg-0001"]}],"tags":["验收"]}`
	// 夹具卡片必须成为“当前卡片版本”：处理阶段已写入自己的卡片，这里覆盖为验收用卡片。
	// 产物版本必须挂在真实任务上（外键），所以显式入队一个分析任务再写版本。
	// 处理阶段已经产生分析任务；版本必须挂在该任务上（外键），所以直接复用它。
	var cardJobID string
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT id FROM processing_jobs WHERE source_type=? AND source_id=? ORDER BY created_at DESC, id DESC LIMIT 1`, string(models.SourceEpisode), epID).Scan(&cardJobID); err != nil {
		t.Fatalf("card job: %v", err)
	}
	vc, err := srv.store.CreateArtifactVersion(ctx, models.SourceEpisode, epID, store.KindKnowledgeCard, "groq", "gpt", "1", cardJobID, card)
	if err != nil {
		t.Fatalf("card version: %v", err)
	}
	if err := srv.store.SetCurrentVersion(ctx, models.SourceEpisode, epID, store.KindKnowledgeCard, vc); err != nil {
		t.Fatal(err)
	}
	if snap, err := srv.store.FreezeSourceSnapshot(ctx, models.SourceEpisode, epID); err == nil {
		anchor := `{"snapshot_id":"` + snap.ID + `","version":1,"position":13.5,"segment_ids":["seg-0003"]}`
		_, _ = srv.store.CreateOwnerNote(ctx, models.OwnerNote{SourceType: string(models.SourceEpisode), SourceID: epID, Kind: "source_note", Content: "13.5 秒的来源笔记", CitationsJSON: `["seg-0003"]`, AnchorJSON: anchor})
	}
	// 只翻译前两句：页内应显示“缺译保留原文”，并保留译文页入口。
	if tr, err := srv.store.GetCurrentVersion(ctx, models.SourceEpisode, epID, store.KindTranscript); err == nil {
		_, _ = srv.store.ReplaceSegmentTranslations(ctx, models.SourceEpisode, epID, tr.Version, "zh",
			[]provider.TranslatedSegment{{ID: "seg-0001", Text: "第一句译文。"}, {ID: "seg-0002", Text: "第二句译文。"}},
			[]provider.Segment{
				{ID: "seg-0001", Start: 0, End: 5, Text: "第一句原文。"},
				{ID: "seg-0002", Start: 5, End: 11, Text: "第二句原文。"},
				{ID: "seg-0003", Start: 11, End: 17, Text: "第三句原文。"},
				{ID: "seg-0004", Start: 17, End: 23, Text: "第四句原文。"},
				{ID: "seg-0005", Start: 23, End: 29, Text: "第五句原文。"},
			}, "groq", "gpt", "player-harness-translate")
	}
	var ids []string
	if tr, err := srv.store.GetCurrentVersion(ctx, models.SourceEpisode, epID, store.KindTranscript); err == nil {
		var payload provider.TranscriptPayload
		if json.Unmarshal([]byte(tr.Payload), &payload) == nil {
			for _, seg := range payload.Segments {
				ids = append(ids, seg.ID)
			}
		}
	}
	return epID, ids
}
