package rss

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/store"
	"github.com/woyin/orangecast/internal/testdb"
)

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := testdb.Open(filepath.Join(t.TempDir(), "test.db"), "../store/migrations", store.Open)
	if err != nil {
		t.Fatalf("打开测试库: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// TestRefreshAll 验证 RefreshAll 抓取 feed 并把 episode 合并入库、更新抓取时间。
// 通过注入 fetchFeed stub 隔离网络（仿 bundleFor 可注入模式）。
func TestRefreshAll(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	p, err := s.CreatePodcast(ctx, "https://feed.example.com/pod.xml", "测试播客", "desc", "")
	if err != nil {
		t.Fatalf("创建播客: %v", err)
	}

	r := NewRefresher(s)
	r.fetchFeed = func(feedURL string) (*models.Podcast, []models.Episode, error) {
		return &models.Podcast{FeedURL: feedURL, Title: "测试播客"}, []models.Episode{
			{GUID: "ep-1", Title: "第一集", AudioURL: "https://cdn.example.com/1.mp3"},
			{GUID: "ep-2", Title: "第二集", AudioURL: "https://cdn.example.com/2.mp3"},
		}, nil
	}

	if err := r.RefreshAll(ctx); err != nil {
		t.Fatalf("RefreshAll 失败: %v", err)
	}

	eps, err := s.ListEpisodes(ctx, p.ID)
	if err != nil {
		t.Fatalf("读取 episodes: %v", err)
	}
	if len(eps) != 2 {
		t.Fatalf("应合并入 2 个 episode，实际 %d", len(eps))
	}

	// 再次刷新同一 feed → 已存在的 guid 被去重，不新增。
	if err := r.RefreshAll(ctx); err != nil {
		t.Fatalf("二次 RefreshAll 失败: %v", err)
	}
	eps, _ = s.ListEpisodes(ctx, p.ID)
	if len(eps) != 2 {
		t.Fatalf("重复刷新不应新增 episode，实际 %d", len(eps))
	}
}

func TestRefreshAll_AutoIngestionRespectsPodcastPolicy(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	p, err := s.CreatePodcast(ctx, "https://feed.example.com/pod.xml", "测试播客", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetPodcastIngestionPolicy(ctx, p.ID, models.IngestionAllNew); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MergeEpisodes(ctx, p.ID, []models.Episode{{GUID: "historical", Title: "历史单集", AudioURL: "https://cdn.example.com/old.mp3"}}); err != nil {
		t.Fatal(err)
	}
	r := NewRefresher(s)
	r.fetchFeed = func(feedURL string) (*models.Podcast, []models.Episode, error) {
		return &models.Podcast{FeedURL: feedURL}, []models.Episode{{GUID: "ep-1", Title: "第一集", AudioURL: "https://cdn.example.com/1.mp3"}}, nil
	}
	if err := r.RefreshAll(ctx); err != nil {
		t.Fatal(err)
	}
	jobs, err := s.ListQueuedOrRunning(ctx)
	if err != nil || len(jobs) != 1 || jobs[0].JobType != models.JobTranscribe || !jobs[0].Automated {
		t.Fatalf("all_new should queue one transcription job: jobs=%+v err=%v", jobs, err)
	}
	// 再刷新同一 feed：没有新 Episode，也不能重复入队。
	if err := r.RefreshAll(ctx); err != nil {
		t.Fatal(err)
	}
	jobs, _ = s.ListQueuedOrRunning(ctx)
	if len(jobs) != 1 {
		t.Fatalf("repeat refresh should not duplicate jobs: %d", len(jobs))
	}
	old, err := s.ListUnprocessedEpisodes(ctx, p.ID)
	if err != nil || len(old) != 1 || old[0].GUID != "historical" {
		t.Fatalf("historical candidates must remain manual: episodes=%+v err=%v", old, err)
	}
}

// TestRefreshAll_FetchErrorContinues 验证单个 feed 抓取失败不影响其余 feed（continue 语义）。
func TestRefreshAll_FetchErrorContinues(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	p1, _ := s.CreatePodcast(ctx, "https://feed.example.com/a.xml", "A", "", "")
	_, _ = s.CreatePodcast(ctx, "https://feed.example.com/b.xml", "B", "", "")

	r := NewRefresher(s)
	r.fetchFeed = func(feedURL string) (*models.Podcast, []models.Episode, error) {
		if feedURL == p1.FeedURL {
			return nil, nil, &feedErr{}
		}
		return &models.Podcast{FeedURL: feedURL}, []models.Episode{
			{GUID: "b-1", Title: "B 第一集", AudioURL: "https://cdn.example.com/b.mp3"},
		}, nil
	}

	// RefreshAll 遇错应跳过并继续，不返回整体错误。
	if err := r.RefreshAll(ctx); err != nil {
		t.Fatalf("RefreshAll 应吞掉单 feed 错误并返回 nil，实际 %v", err)
	}
	eps, _ := s.ListEpisodes(ctx, p1.ID)
	if len(eps) != 0 {
		t.Fatalf("失败的 feed 不应合并 episode，实际 %d", len(eps))
	}
}

type feedErr struct{}

func (e *feedErr) Error() string { return "抓取失败" }

// TestRefreshOne_MergeError 验证 MergeEpisodes 失败时 refreshOne 返回错误。
// 覆盖 refreshOne 中 MergeEpisodes err 分支（删除 episodes 表）。
func TestRefreshOne_MergeError(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	p, _ := s.CreatePodcast(ctx, "https://feed.example.com/pod.xml", "P", "", "")
	r := NewRefresher(s)
	r.fetchFeed = func(feedURL string) (*models.Podcast, []models.Episode, error) {
		return &models.Podcast{FeedURL: feedURL}, []models.Episode{
			{GUID: "ep-1", Title: "第一集", AudioURL: "https://cdn.example.com/1.mp3"},
		}, nil
	}
	// 删除 episodes 表 → MergeEpisodes 写入失败
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE episodes`); err != nil {
		t.Fatalf("DROP TABLE episodes: %v", err)
	}
	if err := r.refreshOne(ctx, p); err == nil {
		t.Fatal("episodes 表缺失时 refreshOne 应报错")
	}
}

// TestRefresher_StartStop 验证 Refresher 的 cron 启动/停止可安全调用（不 panic）。
func TestRefresher_StartStop(t *testing.T) {
	r := NewRefresher(nil)
	r.Start()
	r.Start() // 重复启动应安全
	r.Stop()
	r.Stop() // 重复停止应安全
}

// TestRefresher_RunScheduled 验证 cron 定时入口触发刷新并合并 episode。
func TestRefresher_RunScheduled(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	p, _ := s.CreatePodcast(ctx, "https://feed.example.com/pod.xml", "测试播客", "desc", "")
	r := NewRefresher(s)
	r.fetchFeed = func(feedURL string) (*models.Podcast, []models.Episode, error) {
		return &models.Podcast{FeedURL: feedURL}, []models.Episode{
			{GUID: "ep-1", Title: "第一集", AudioURL: "https://cdn.example.com/1.mp3"},
		}, nil
	}
	// 直接调用 cron 入口（不等待 30 分钟调度）
	r.runScheduled()
	eps, _ := s.ListEpisodes(ctx, p.ID)
	if len(eps) != 1 {
		t.Errorf("runScheduled 应合并 1 集，实际 %d", len(eps))
	}
}

// TestRefresher_RunScheduled_Error 验证 RefreshAll 失败时 runScheduled 记录日志且不 panic。
func TestRefresher_RunScheduled_Error(t *testing.T) {
	s := newTestStore(t)
	r := NewRefresher(s)
	// 关闭 DB → ListPodcastsForRefresh 失败 → RefreshAll 返回错误 → runScheduled 记录日志
	s.Close()
	r.runScheduled()
}

// TestRefreshAll_FilteredIngestionAppliesKeywords 验证 Filtered 策略只对命中
// 包含关键词、且未命中排除关键词的新单集自动入队（旅程第 2 步关键路径）。
func TestRefreshAll_FilteredIngestionAppliesKeywords(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	p, err := s.CreatePodcast(ctx, "https://feed.example.com/pod.xml", "测试播客", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetPodcastIngestionPolicyWithFilters(ctx, p.ID, models.IngestionFiltered, "AI, 深度学习", "赞助,preview"); err != nil {
		t.Fatal(err)
	}
	r := NewRefresher(s)
	r.fetchFeed = func(feedURL string) (*models.Podcast, []models.Episode, error) {
		return &models.Podcast{FeedURL: feedURL}, []models.Episode{
			{GUID: "hit-title", Title: "第 1 集：AI 如何改变科研", AudioURL: "https://cdn.example.com/1.mp3"},
			{GUID: "hit-desc", Title: "第 2 集：闲聊", Description: "本期深度学习专题", AudioURL: "https://cdn.example.com/2.mp3"},
			{GUID: "excluded", Title: "第 3 集：AI 赞助特辑", AudioURL: "https://cdn.example.com/3.mp3"},
			{GUID: "miss", Title: "第 4 集：美食之旅", AudioURL: "https://cdn.example.com/4.mp3"},
		}, nil
	}
	if err := r.RefreshAll(ctx); err != nil {
		t.Fatalf("RefreshAll: %v", err)
	}
	jobs, err := s.ListQueuedOrRunning(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, job := range jobs {
		got[job.SourceID] = true
	}
	eps, _ := s.ListEpisodes(ctx, p.ID)
	byGUID := map[string]string{}
	for _, ep := range eps {
		byGUID[ep.GUID] = ep.ID
	}
	if len(jobs) != 2 || !got[byGUID["hit-title"]] || !got[byGUID["hit-desc"]] {
		t.Fatalf("Filtered 应只入队命中关键词的两集：jobs=%+v", jobs)
	}
	if got[byGUID["excluded"]] || got[byGUID["miss"]] {
		t.Fatalf("排除关键词与未命中单集不得入队：jobs=%+v", jobs)
	}
}

// TestMatchesIngestionFilter 验证关键词解析与匹配的边界行为。
func TestMatchesIngestionFilter(t *testing.T) {
	episode := &models.Episode{Title: "Episode: AI Research", Description: "A deep dive"}
	cases := []struct {
		name         string
		include, exc string
		want         bool
	}{
		{"无关键词默认放行", "", "", true},
		{"标题命中包含词", "ai, ", "", true},
		{"描述命中包含词", "deep dive", "", true},
		{"大小写不敏感", "EPISODE", "", true},
		{"排除词命中则拒绝", "ai", "research", false},
		{"包含未命中则拒绝", "climate", "", false},
		{"逗号分隔与空格容忍", " ai , deep ", "", true},
	}
	for _, tc := range cases {
		if got := matchesIngestionFilter(episode, tc.include, tc.exc); got != tc.want {
			t.Fatalf("%s: matchesIngestionFilter(%q, %q) = %v, want %v", tc.name, tc.include, tc.exc, got, tc.want)
		}
	}
}

// TestRefreshAll_SnapshotsProcessingDepth B05：入队时冻结处理深度快照；
// 入队后修改深度不影响已排队任务的快照。
func TestRefreshAll_SnapshotsProcessingDepth(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	p, err := s.CreatePodcast(ctx, "https://feed.example.com/depth.xml", "深度播客", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetPodcastIngestionPolicy(ctx, p.ID, models.IngestionAllNew); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPodcastProcessingDepth(ctx, p.ID, models.DepthKnowledgeDJ); err != nil {
		t.Fatal(err)
	}
	r := NewRefresher(s)
	r.fetchFeed = func(feedURL string) (*models.Podcast, []models.Episode, error) {
		// fetchFeed 返回的 Podcast 带 Owner 当前设置的深度。
		pod := &models.Podcast{FeedURL: feedURL, IngestionPolicy: string(models.IngestionAllNew), ProcessingDepth: string(models.DepthKnowledgeDJ)}
		return pod, []models.Episode{{GUID: "depth-1", Title: "深度单集", AudioURL: "https://cdn.example.com/d.mp3"}}, nil
	}
	if err := r.RefreshAll(ctx); err != nil {
		t.Fatal(err)
	}
	jobs, err := s.ListQueuedOrRunning(ctx)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("应入队一个任务: %v", err)
	}
	exec, err := s.GetJobExecution(ctx, jobs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(exec.InputSnapshotJSON, `"processing_depth":"knowledge_dj"`) {
		t.Fatalf("入队快照应冻结处理深度: %s", exec.InputSnapshotJSON)
	}
	// 入队后把深度改回 knowledge：已排队任务的快照不变。
	if err := s.SetPodcastProcessingDepth(ctx, p.ID, models.DepthKnowledge); err != nil {
		t.Fatal(err)
	}
	exec, _ = s.GetJobExecution(ctx, jobs[0].ID)
	if !strings.Contains(exec.InputSnapshotJSON, `"processing_depth":"knowledge_dj"`) {
		t.Fatalf("已排队任务快照不应随设置漂移: %s", exec.InputSnapshotJSON)
	}
	pod, _ := s.GetPodcastByID(ctx, p.ID)
	if pod.ProcessingDepth != string(models.DepthKnowledge) {
		t.Fatalf("订阅深度应已更新: %+v", pod)
	}
}

// TestBackfillChapters_FillsMissingAndSkipsFailures 覆盖旧单集章节回补：
// 章节为空的单集被回补；外部章节不可用时保持空值，不写占位章节。
func TestBackfillChapters_FillsMissingAndSkipsFailures(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p, err := s.CreatePodcast(ctx, "https://feed.example.com/backfill.xml", "回补播客", "", "")
	if err != nil {
		t.Fatal(err)
	}
	end := 60.0
	eps := []models.Episode{
		{GUID: "bf-1", Title: "缺章节", AudioURL: "https://cdn.example.com/1.mp3",
			ChaptersURL: "https://cdn.example.com/1-chapters.json"},
		{GUID: "bf-2", Title: "章节不可用", AudioURL: "https://cdn.example.com/2.mp3",
			ChaptersURL: "https://cdn.example.com/broken.json"},
		{GUID: "bf-4", Title: "章节 JSON 失败但有简介", AudioURL: "https://cdn.example.com/4.mp3",
			ChaptersURL: "https://cdn.example.com/with-fallback.json", Description: "00:00 原作者简介章节"},
		{GUID: "bf-3", Title: "已有章节", AudioURL: "https://cdn.example.com/3.mp3",
			Chapters: []models.ShownotesChapter{{Title: "已有", StartSeconds: 0, EndSeconds: &end, Source: "shownotes"}}},
	}
	if _, err := s.MergeEpisodes(ctx, p.ID, eps); err != nil {
		t.Fatal(err)
	}

	r := NewRefresher(s)
	var asked []string
	r.fetchChapters = func(ctx context.Context, chaptersURL, description string, duration float64) ([]models.ShownotesChapter, string, error) {
		asked = append(asked, chaptersURL)
		if chaptersURL == "https://cdn.example.com/with-fallback.json" {
			return shownotesWithBounds(description, duration), chapterSourceNote, errors.New("章节 JSON 不可用")
		}
		if chaptersURL != "https://cdn.example.com/1-chapters.json" {
			return nil, "", errors.New("章节 JSON 不可用")
		}
		return []models.ShownotesChapter{{Title: "回补章节", StartSeconds: 0, EndSeconds: &end, Source: "podcast_chapters_json"}}, "podcast_chapters_json", nil
	}
	if err := r.backfillChapters(ctx, p); err != nil {
		t.Fatal(err)
	}
	// 已有章节的单集不应再次抓取。
	if len(asked) != 3 {
		t.Fatalf("应只请求缺章节的单集，实际 %v", asked)
	}
	got, err := s.ListEpisodes(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	byGUID := map[string]*models.Episode{}
	for _, ep := range got {
		byGUID[ep.GUID] = ep
	}
	if len(byGUID["bf-1"].Chapters) != 1 || byGUID["bf-1"].Chapters[0].Title != "回补章节" {
		t.Errorf("缺章节单集应被回补: %+v", byGUID["bf-1"].Chapters)
	}
	if len(byGUID["bf-2"].Chapters) != 0 {
		t.Errorf("章节不可用时应保持空值，不写占位: %+v", byGUID["bf-2"].Chapters)
	}
	if len(byGUID["bf-4"].Chapters) != 1 || byGUID["bf-4"].Chapters[0].Source != chapterSourceNote {
		t.Errorf("章节 JSON 失败时应保留原作者简介章节: %+v", byGUID["bf-4"].Chapters)
	}
	if len(byGUID["bf-3"].Chapters) != 1 || byGUID["bf-3"].Chapters[0].Title != "已有" {
		t.Errorf("已有章节不应被覆盖: %+v", byGUID["bf-3"].Chapters)
	}
}
