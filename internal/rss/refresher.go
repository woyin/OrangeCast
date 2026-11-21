// Package rss 实现 Podcast feed 抓取、解析（gofeed）与 30 分钟周期刷新调度。
// feed.go 提供 FetchFeed（复用 safehttp SSRF 防护客户端）与 parseFeed；
// refresher.go 用 robfig/cron 定时拉取新 Episode 并 MergeEpisodes 入库。
package rss

import (
	"context"
	"encoding/json"
	"log"
	"strings"

	"github.com/robfig/cron/v3"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/store"
)

// Refresher 定时刷新所有播客 feed 的调度器。
type Refresher struct {
	cron      *cron.Cron
	store     *store.Store
	fetchFeed func(string) (*models.Podcast, []models.Episode, error) // 可注入（测试用），默认走 FetchFeed
	// fetchChapters 可注入（测试用），默认走 RefreshEpisodeChapters：
	// 先读 Podcasting 2.0 章节 JSON，失败或未声明时回退简介时间轴。
	fetchChapters func(ctx context.Context, chaptersURL, description string, durationSeconds float64) ([]models.ShownotesChapter, string, error)
}

// NewRefresher 创建刷新器，每 30 分钟跑一次。
func NewRefresher(s *store.Store) *Refresher {
	r := &Refresher{cron: cron.New(), store: s, fetchFeed: FetchFeed, fetchChapters: RefreshEpisodeChapters}
	r.cron.AddFunc("*/30 * * * *", r.runScheduled)
	return r
}

// Start 启动定时刷新调度。
func (r *Refresher) Start() { r.cron.Start() }

// Stop 停止定时刷新调度。
func (r *Refresher) Stop() { r.cron.Stop() }

// runScheduled cron 定时调用的入口：刷新失败仅记录日志，不中断调度。
func (r *Refresher) runScheduled() {
	if err := r.RefreshAll(context.Background()); err != nil {
		log.Printf("cron 刷新失败: %v", err)
	}
}

// RefreshAll 按 last_fetched_at ASC 取一批（25 个）刷新。
// 新 Episode 是否自动入队由 Podcast 的 IngestionPolicy 决定；默认 manual 不产生 AI 调用。
func (r *Refresher) RefreshAll(ctx context.Context) error {
	podcasts, err := r.store.ListPodcastsForRefresh(ctx, 25)
	if err != nil {
		return err
	}
	for _, p := range podcasts {
		if err := r.refreshOne(ctx, p); err != nil {
			log.Printf("刷新播客 %s (%s) 失败: %v", p.ID, p.Title, err)
			continue
		}
	}
	return nil
}

func (r *Refresher) refreshOne(ctx context.Context, p *models.Podcast) error {
	_, eps, err := r.fetchFeed(p.FeedURL)
	if err != nil {
		return err
	}
	knownCandidates := make(map[string]struct{})
	automatic := p.IngestionPolicy == string(models.IngestionAllNew) || p.IngestionPolicy == string(models.IngestionFiltered)
	if automatic {
		candidates, err := r.store.ListUnprocessedEpisodes(ctx, p.ID)
		if err != nil {
			return err
		}
		for _, episode := range candidates {
			knownCandidates[episode.ID] = struct{}{}
		}
	}
	if _, err := r.store.MergeEpisodes(ctx, p.ID, eps); err != nil {
		return err
	}
	// 章节回补：只处理章节仍为空的单集，避免每轮重复抓取外部章节 JSON。
	if err := r.backfillChapters(ctx, p); err != nil {
		log.Printf("回补播客 %s 章节失败: %v", p.ID, err)
	}
	if automatic {
		candidates, err := r.store.ListUnprocessedEpisodes(ctx, p.ID)
		if err != nil {
			return err
		}
		for _, episode := range candidates {
			if _, existed := knownCandidates[episode.ID]; existed {
				continue
			}
			if p.IngestionPolicy == string(models.IngestionFiltered) && !matchesIngestionFilter(episode, p.IngestionIncludeKeywords, p.IngestionExcludeKeywords) {
				continue
			}
			// B05：入队时冻结处理深度与策略快照；已排队任务不随设置漂移。
			snapshot, err := json.Marshal(map[string]string{
				"processing_depth": p.ProcessingDepth,
				"ingestion_policy": p.IngestionPolicy,
			})
			if err != nil {
				return err
			}
			if _, err := r.store.EnqueueIngestionJobWithSnapshot(ctx, models.SourceEpisode, episode.ID, models.JobTranscribe, string(snapshot)); err != nil {
				return err
			}
		}
	}
	return r.store.UpdatePodcastFetched(ctx, p.ID)
}

func matchesIngestionFilter(episode *models.Episode, includeCSV, excludeCSV string) bool {
	haystack := strings.ToLower(episode.Title + "\n" + episode.Description)
	parse := func(value string) []string {
		var out []string
		for _, item := range strings.Split(value, ",") {
			item = strings.ToLower(strings.TrimSpace(item))
			if item != "" {
				out = append(out, item)
			}
		}
		return out
	}
	for _, word := range parse(excludeCSV) {
		if strings.Contains(haystack, word) {
			return false
		}
	}
	include := parse(includeCSV)
	if len(include) == 0 {
		return true
	}
	for _, word := range include {
		if strings.Contains(haystack, word) {
			return true
		}
	}
	return false
}

// chapterBackfillBatch 是每轮刷新回补章节的单集数量上限。
const chapterBackfillBatch = 10

// backfillChapters 为章节为空的单集补齐章节。单集失败只记录日志，不中断整轮刷新，
// 也不写入占位章节——没有可用章节时保持空值，界面不显示伪造时间轴。
func (r *Refresher) backfillChapters(ctx context.Context, p *models.Podcast) error {
	episodes, err := r.store.ListEpisodesMissingChapters(ctx, p.ID, chapterBackfillBatch)
	if err != nil {
		return err
	}
	fetch := r.fetchChapters
	if fetch == nil {
		fetch = RefreshEpisodeChapters
	}
	for _, ep := range episodes {
		duration := 0.0
		if ep.DurationSeconds != nil {
			duration = float64(*ep.DurationSeconds)
		}
		chapters, _, err := fetch(ctx, ep.ChaptersURL, ep.Description, duration)
		if err != nil {
			log.Printf("单集 %s 节目方章节不可用: %v", ep.ID, err)
		}
		if len(chapters) == 0 {
			continue
		}
		if err := r.store.UpdateEpisodeChapters(ctx, ep.ID, chapters); err != nil {
			log.Printf("写入单集 %s 章节失败: %v", ep.ID, err)
		}
	}
	return nil
}
