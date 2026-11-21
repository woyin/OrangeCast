package rss

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mmcdole/gofeed"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/safehttp"
)

const (
	maxFeedSize       = 16 << 20 // 16MB
	maxChaptersSize   = 1 << 20  // 1MB，章节 JSON 远小于 feed 本身
	maxChaptersCount  = 500      // 单集章节数上限，防止异常 JSON 撑爆界面
	chapterSourceRSS  = "podcast_chapters_json"
	chapterSourceNote = "shownotes"
)

// feedClient 共享安全 HTTP 客户端（SSRF 防护 + 重定向限制 + 超时），
// 与 Episode 音频下载复用同一客户端（ADR-0013）。
var feedClient = safehttp.NewClient(10, maxFeedSize, 30*time.Second)

// FetchFeed 抓取并解析 RSS feed。含 SSRF 防护 + 大小限制。
// 返回解析后的 podcast 元信息与 episode 列表（episode 的音频 URL 也校验过 http(s)）。
func FetchFeed(feedURL string) (*models.Podcast, []models.Episode, error) {
	if err := safehttp.ValidateURL(feedURL); err != nil {
		return nil, nil, err
	}
	resp, err := feedClient.Get(feedURL)
	if err != nil {
		return nil, nil, fmt.Errorf("抓取 feed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, nil, fmt.Errorf("feed 返回 HTTP %d", resp.StatusCode)
	}
	body := safehttp.LimitBody(resp.Body, maxFeedSize)

	fp := gofeed.NewParser()
	feed, err := fp.Parse(body)
	if err != nil {
		return nil, nil, fmt.Errorf("解析 feed: %w", err)
	}

	return parseFeed(feed, feedURL)
}

// parseFeed 把已解析的 gofeed.Feed 转换为领域模型（Podcast + Episodes）。
// 与网络抓取解耦，便于纯单元测试。
func parseFeed(feed *gofeed.Feed, feedURL string) (*models.Podcast, []models.Episode, error) {
	podcast := &models.Podcast{
		FeedURL:     feedURL,
		Title:       feed.Title,
		Description: feed.Description,
	}
	if feed.Image != nil {
		podcast.ImageURL = feed.Image.URL
	}
	var episodes []models.Episode
	for _, item := range feed.Items {
		audioURL := firstEnclosureURL(item)
		if audioURL == "" || !strings.HasPrefix(audioURL, "http") {
			continue // 无音频的条目跳过
		}
		guid := item.GUID
		if guid == "" {
			guid = item.Link
		}
		if guid == "" {
			continue
		}
		ep := models.Episode{
			GUID:        guid,
			Title:       item.Title,
			Description: item.Description,
			AudioURL:    audioURL,
			ChaptersURL: chaptersURL(item),
		}
		// 声明了节目方章节时，先由后台尝试 JSON，失败后才持久化简介章节。
		if ep.ChaptersURL == "" {
			ep.Chapters = shownotesWithBounds(item.Description, 0)
		}
		if item.PublishedParsed != nil {
			t := item.PublishedParsed.UTC().Format(time.RFC3339)
			ep.PublishedAt = &t
		}
		episodes = append(episodes, ep)
	}
	return podcast, episodes, nil
}

func firstEnclosureURL(item *gofeed.Item) string {
	for _, e := range item.Enclosures {
		if strings.HasPrefix(e.Type, "audio") || strings.HasSuffix(strings.ToLower(e.URL), ".mp3") ||
			strings.HasSuffix(strings.ToLower(e.URL), ".m4a") || strings.HasSuffix(strings.ToLower(e.URL), ".wav") {
			return e.URL
		}
	}
	return ""
}

var (
	htmlTagRe       = regexp.MustCompile(`<[^>]+>`)
	shownotesTimeRe = regexp.MustCompile(`^(?:[-*•\s]*)(?:\[|\()?(\d{1,2}:)?(\d{1,2}):(\d{2})(?:\]|\))?[\s\-–—:：]+(.+)$`)
)

// ParseShownotesChapters 从单集简介（Shownotes）中提取时间轴章节（例如 "00:12:30 嘉宾出场"）。
// 按起始秒数升序去重返回；无匹配时返回空切片。
func ParseShownotesChapters(description string) []models.ShownotesChapter {
	if strings.TrimSpace(description) == "" {
		return nil
	}
	normalized := strings.NewReplacer("<br>", "\n", "<br/>", "\n", "<br />", "\n", "</p>", "\n", "</li>", "\n").Replace(description)
	normalized = html.UnescapeString(htmlTagRe.ReplaceAllString(normalized, ""))
	var out []models.ShownotesChapter
	seen := map[int]bool{}
	for _, rawLine := range strings.Split(normalized, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || len([]rune(line)) > 160 {
			continue
		}
		m := shownotesTimeRe.FindStringSubmatch(line)
		if len(m) != 5 {
			continue
		}
		hours := 0
		if m[1] != "" {
			hours, _ = strconv.Atoi(strings.TrimSuffix(m[1], ":"))
		}
		mins, _ := strconv.Atoi(m[2])
		secs, _ := strconv.Atoi(m[3])
		if mins >= 60 || secs >= 60 {
			continue
		}
		total := hours*3600 + mins*60 + secs
		title := strings.TrimSpace(m[4])
		if title == "" || seen[total] {
			continue
		}
		seen[total] = true
		out = append(out, models.ShownotesChapter{Title: title, StartSeconds: float64(total)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartSeconds < out[j].StartSeconds })
	return out
}

// chaptersURL 读取 Podcasting 2.0 <podcast:chapters> 声明的章节 JSON 地址。
// 未声明、非 http(s) 或为空时返回空串。
func chaptersURL(item *gofeed.Item) string {
	byNS, ok := item.Extensions["podcast"]
	if !ok {
		return ""
	}
	for _, ext := range byNS["chapters"] {
		raw := strings.TrimSpace(ext.Attrs["url"])
		if raw == "" {
			continue
		}
		if err := safehttp.ValidateURL(raw); err != nil {
			return ""
		}
		return raw
	}
	return ""
}

// chaptersJSON 是 Podcasting 2.0 章节 JSON 的最小结构。
// 只接受数组形式的 chapters；字段缺失或类型不符的条目被跳过。
type chaptersJSON struct {
	Version  string `json:"version"`
	Chapters []struct {
		StartTime *float64 `json:"startTime"`
		EndTime   float64  `json:"endTime"`
		Title     string   `json:"title"`
	} `json:"chapters"`
}

// ParseChaptersJSON 解析 Podcasting 2.0 章节 JSON。
// 返回章节带来源与版本，start/end 只来自文件本身；结束时间缺失时由下一章起点或时长补齐。
// durationSeconds 为 0 表示时长未知，此时最后一章没有结束时间。
func ParseChaptersJSON(raw []byte, durationSeconds float64) ([]models.ShownotesChapter, error) {
	if len(raw) == 0 {
		return nil, errors.New("章节 JSON 为空")
	}
	var doc chaptersJSON
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("解析章节 JSON: %w", err)
	}
	if len(doc.Chapters) == 0 {
		return nil, errors.New("章节 JSON 没有章节")
	}
	if len(doc.Chapters) > maxChaptersCount {
		return nil, fmt.Errorf("章节数量超过上限 %d", maxChaptersCount)
	}
	version := strings.TrimSpace(doc.Version)
	if version == "" {
		version = "1.0"
	}
	type entry struct {
		title      string
		start, end float64
		hasEnd     bool
	}
	var entries []entry
	seen := map[float64]bool{}
	for _, ch := range doc.Chapters {
		title := strings.TrimSpace(ch.Title)
		if title == "" {
			continue
		}
		if ch.StartTime == nil || *ch.StartTime < 0 || seen[*ch.StartTime] {
			continue
		}
		start := *ch.StartTime
		if durationSeconds > 0 && start >= durationSeconds {
			continue
		}
		seen[start] = true
		e := entry{title: title, start: start}
		if ch.EndTime > start {
			e.end, e.hasEnd = ch.EndTime, true
		}
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		return nil, errors.New("章节 JSON 没有合法章节")
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].start < entries[j].start })
	out := make([]models.ShownotesChapter, 0, len(entries))
	for i, e := range entries {
		end := e.end
		if !e.hasEnd && i+1 < len(entries) {
			end = entries[i+1].start
		} else if !e.hasEnd && durationSeconds > 0 {
			end = durationSeconds
		}
		if durationSeconds > 0 && end > durationSeconds {
			end = durationSeconds
		}
		var endTime *float64
		if end > e.start {
			endTime = &end
		}
		out = append(out, models.ShownotesChapter{
			Title:        e.title,
			StartSeconds: e.start,
			EndSeconds:   endTime,
			Source:       chapterSourceRSS,
			Version:      version,
		})
	}
	return out, nil
}

// FetchChaptersJSON 用与 feed 相同的 safehttp 客户端读取章节 JSON，受上下文、大小与超时约束。
func FetchChaptersJSON(ctx context.Context, chaptersURL string) ([]byte, error) {
	if err := safehttp.ValidateURL(chaptersURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, chaptersURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := feedClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("抓取章节 JSON: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("章节 JSON 返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(safehttp.LimitBody(resp.Body, maxChaptersSize+1))
	if err != nil {
		return nil, fmt.Errorf("读取章节 JSON: %w", err)
	}
	if len(body) > maxChaptersSize {
		return nil, errors.New("章节 JSON 超过大小上限")
	}
	return body, nil
}

// RefreshEpisodeChapters 为单集补齐章节：先取 Podcasting 2.0 章节 JSON，失败或未声明时回退简介时间轴。
// 返回值说明章节来源，便于调用方记录回退原因而不谎称命中。
func RefreshEpisodeChapters(ctx context.Context, chaptersURL, description string, durationSeconds float64) ([]models.ShownotesChapter, string, error) {
	if strings.TrimSpace(chaptersURL) != "" {
		raw, err := FetchChaptersJSON(ctx, chaptersURL)
		if err == nil {
			if parsed, perr := ParseChaptersJSON(raw, durationSeconds); perr == nil {
				return parsed, chapterSourceRSS, nil
			} else {
				err = perr
			}
		}
		fallback := shownotesWithBounds(description, durationSeconds)
		if len(fallback) > 0 {
			return fallback, chapterSourceNote, err
		}
		return nil, "", err
	}
	fallback := shownotesWithBounds(description, durationSeconds)
	if len(fallback) == 0 {
		return nil, "", nil
	}
	return fallback, chapterSourceNote, nil
}

// shownotesWithBounds 给简介时间轴章节补上结束时间与来源标记。
func shownotesWithBounds(description string, durationSeconds float64) []models.ShownotesChapter {
	chapters := ParseShownotesChapters(description)
	if len(chapters) == 0 {
		return nil
	}
	for i := range chapters {
		var end float64
		if i+1 < len(chapters) {
			end = chapters[i+1].StartSeconds
		} else if durationSeconds > chapters[i].StartSeconds {
			end = durationSeconds
		} else {
			end = 0
		}
		chapters[i].Source = chapterSourceNote
		if end > chapters[i].StartSeconds {
			endCopy := end
			chapters[i].EndSeconds = &endCopy
		}
	}
	return chapters
}
