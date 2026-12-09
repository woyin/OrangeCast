package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html/atom"

	xhtml "golang.org/x/net/html"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/safehttp"
)

// PodcastDiscoveryItem 表示站内发现搜索返回的一条候选播客订阅源。
type PodcastDiscoveryItem struct {
	Title       string `json:"title"`
	Author      string `json:"author"`
	FeedURL     string `json:"feed_url"`
	ImageURL    string `json:"image_url,omitempty"`
	SourceHint  string `json:"source_hint,omitempty"`
	EpisodeLink string `json:"episode_link,omitempty"`
}

const (
	maxDiscoverPageBytes = 1 << 20
	// 页面抓取上限：重定向由客户端逐跳校验，超时与大小都在这里统一约束。
	discoverPageTimeout = 12 * time.Second
)

func defaultDiscoverPodcasts(ctx context.Context, query string) ([]PodcastDiscoveryItem, error) {
	return discoverPodcastsWith(ctx, query, safehttp.NewClient(5, maxDiscoverPageBytes, discoverPageTimeout), "https://itunes.apple.com/search", safehttp.ValidateURL)
}

// discoverPodcastsWith 是发现流程的可注入实现：站内关键词检索公开目录，
// 或从节目主页/单集链接解析出 RSS 订阅地址与单集导入入口。
// 无法确认时明确报错，不把无关结果伪装成命中。
func discoverPodcastsWith(ctx context.Context, query string, client *http.Client, searchEndpoint string, validateURL func(string) error) ([]PodcastDiscoveryItem, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	if !isHTTPURL(query) {
		return searchPodcastDirectory(ctx, query, client, searchEndpoint)
	}
	if validateURL != nil {
		if err := validateURL(query); err != nil {
			return nil, err
		}
	}
	return discoverFromPage(ctx, query, client, searchEndpoint)
}

func isHTTPURL(raw string) bool {
	return strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://")
}

// searchPodcastDirectory 用关键词检索公开播客目录（iTunes Search API）。
func searchPodcastDirectory(ctx context.Context, query string, client *http.Client, searchEndpoint string) ([]PodcastDiscoveryItem, error) {
	apiURL := searchEndpoint + "?media=podcast&entity=podcast&limit=8&term=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("搜索播客目录失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("播客目录返回 HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Results []struct {
			CollectionName string `json:"collectionName"`
			ArtistName     string `json:"artistName"`
			FeedURL        string `json:"feedUrl"`
			ArtworkUrl100  string `json:"artworkUrl100"`
		} `json:"results"`
	}
	if err := json.NewDecoder(safehttp.LimitBody(resp.Body, 2<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("解析播客目录响应失败：%w", err)
	}
	var out []PodcastDiscoveryItem
	for _, r := range payload.Results {
		if strings.TrimSpace(r.FeedURL) == "" {
			continue
		}
		out = append(out, PodcastDiscoveryItem{
			Title:      strings.TrimSpace(r.CollectionName),
			Author:     strings.TrimSpace(r.ArtistName),
			FeedURL:    strings.TrimSpace(r.FeedURL),
			ImageURL:   strings.TrimSpace(r.ArtworkUrl100),
			SourceHint: "来自公开播客目录的关键词检索结果",
		})
	}
	return out, nil
}

// pageInfo 是从一个网页里解析出的可判定信息。
type pageInfo struct {
	Title        string
	Author       string
	ImageURL     string
	RSSHrefs     []string
	XiaoyuzhouID string // 小宇宙节目 id（pid）
	EpisodeID    string // 小宇宙单集 id
}

// discoverFromPage 抓取页面并尝试得到 RSS 订阅地址。
func discoverFromPage(ctx context.Context, pageURL string, client *http.Client, searchEndpoint string) ([]PodcastDiscoveryItem, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		// 重定向超限、目标不可达、SSRF 拦截都在这里明确失败。
		return nil, fmt.Errorf("抓取页面失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("页面返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(safehttp.LimitBody(resp.Body, maxDiscoverPageBytes))
	if err != nil {
		return nil, fmt.Errorf("读取页面失败：%w", err)
	}
	// 相对链接必须相对最终 URL 解析，否则重定向后得到的地址会错。
	finalURL := pageURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	info := parsePageInfo(string(body))

	// 单集页即使没有 __NEXT_DATA__，地址里带 /episode/ 也足以判定为单集导入入口。
	if info.EpisodeID == "" && pageHasEpisodePath(finalURL) {
		if m := xiaoyuzhouEpisodeRe.FindStringSubmatch(finalURL); len(m) == 2 {
			info.EpisodeID = m[1]
		}
	}
	if info.EpisodeID != "" {
		items := []PodcastDiscoveryItem{{
			Title:       orDefault(info.Title, "小宇宙单集"),
			Author:      info.Author,
			ImageURL:    info.ImageURL,
			EpisodeLink: pageURL,
			SourceHint:  "检测到小宇宙单集地址，可直接前往“链接导入”抓取本集音频。",
		}}
		if feed := matchFeedByTitle(ctx, info.Title, client, searchEndpoint); feed != nil {
			items = append(items, *feed)
		}
		return items, nil
	}

	if len(info.RSSHrefs) > 0 {
		var items []PodcastDiscoveryItem
		for _, href := range info.RSSHrefs {
			resolved, ok := resolveURL(finalURL, href)
			if !ok {
				continue
			}
			items = append(items, PodcastDiscoveryItem{
				Title:      orDefault(info.Title, resolved),
				Author:     info.Author,
				ImageURL:   info.ImageURL,
				FeedURL:    resolved,
				SourceHint: "从页面解析到 RSS 订阅地址",
			})
		}
		if len(items) > 0 {
			return items, nil
		}
	}

	// 页面自身没有 RSS 声明时，用页面标题在公开目录里找同名节目。
	// 只有标题归一化后完全一致才认作命中，避免把无关节目当成结果。
	if info.Title != "" {
		if feed := matchFeedByTitle(ctx, info.Title, client, searchEndpoint); feed != nil {
			if info.XiaoyuzhouID != "" {
				feed.SourceHint = "小宇宙节目页未声明 RSS，按节目标题在公开目录精确匹配得到"
			}
			return []PodcastDiscoveryItem{*feed}, nil
		}
	}
	return nil, errors.New("该页面没有可用的 RSS 订阅地址，也没有在公开目录找到同名节目")
}

func orDefault(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

// resolveURL 把相对链接解析成绝对地址；只接受 http(s)。
func resolveURL(base, ref string) (string, bool) {
	baseURL, err := url.Parse(base)
	if err != nil {
		return "", false
	}
	refURL, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return "", false
	}
	resolved := baseURL.ResolveReference(refURL)
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return "", false
	}
	return resolved.String(), true
}

// matchFeedByTitle 在公开目录里按标题精确匹配一个节目；没有精确命中时返回 nil。
func matchFeedByTitle(ctx context.Context, title string, client *http.Client, searchEndpoint string) *PodcastDiscoveryItem {
	want := normalizePodcastTitle(title)
	if want == "" {
		return nil
	}
	items, err := searchPodcastDirectory(ctx, title, client, searchEndpoint)
	if err != nil {
		return nil
	}
	for _, item := range items {
		if normalizePodcastTitle(item.Title) != want {
			continue
		}
		return &PodcastDiscoveryItem{
			Title:      item.Title,
			Author:     item.Author,
			FeedURL:    item.FeedURL,
			ImageURL:   item.ImageURL,
			SourceHint: "按页面标题在公开目录精确匹配",
		}
	}
	return nil
}

var (
	xiaoyuzhouSuffixRe = regexp.MustCompile(`\s*[-|–—]\s*小宇宙.*$`)
	spaceRunRe         = regexp.MustCompile(`\s+`)
)

// normalizePodcastTitle 归一化节目标题，用于判断是否同名：
// 去掉小宇宙页面标题后缀、常见分隔符与全部空白差异，并统一大小写。
func normalizePodcastTitle(title string) string {
	t := html.UnescapeString(strings.TrimSpace(title))
	t = xiaoyuzhouSuffixRe.ReplaceAllString(t, "")
	t = spaceRunRe.ReplaceAllString(t, "")
	t = strings.ToLower(t)
	return strings.Trim(t, "《》“”\"'·-–—|")
}

// parsePageInfo 用真正的 HTML 解析器提取标题、作者、封面、RSS 声明与小宇宙标识。
// 只读取 <head>/<body> 中显式出现的字段，不猜测缺失信息。
func parsePageInfo(page string) pageInfo {
	info := pageInfo{}
	doc, err := xhtml.Parse(strings.NewReader(page))
	if err != nil {
		return info
	}
	walkPageInfo(doc, &info)
	info.Title = strings.TrimSpace(html.UnescapeString(info.Title))
	return info
}

func walkPageInfo(n *xhtml.Node, info *pageInfo) {
	if n.Type == xhtml.ElementNode {
		applyPageElement(n, info)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkPageInfo(c, info)
	}
}

func applyPageElement(n *xhtml.Node, info *pageInfo) {
	switch n.DataAtom {
	case atom.Title:
		if info.Title == "" && n.FirstChild != nil {
			info.Title = strings.TrimSpace(n.FirstChild.Data)
		}
	case atom.Link:
		applyPageRSSLink(n, info)
	case atom.Meta:
		applyPageMeta(n, info)
	case atom.A:
		if href, ok := attrValue(n, "href"); ok {
			if id, matched := xiaoyuzhouPodcastID(href); matched {
				info.XiaoyuzhouID = id
			}
		}
	case atom.Script:
		if id, ok := attrValue(n, "id"); ok && id == "__NEXT_DATA__" && n.FirstChild != nil {
			applyXiaoyuzhouNextData(info, n.FirstChild.Data)
		}
	}
}

func applyPageRSSLink(n *xhtml.Node, info *pageInfo) {
	var rel, typ, href string
	for _, a := range n.Attr {
		switch strings.ToLower(a.Key) {
		case "rel":
			rel = strings.ToLower(strings.TrimSpace(a.Val))
		case "type":
			typ = strings.ToLower(strings.TrimSpace(a.Val))
		case "href":
			href = strings.TrimSpace(a.Val)
		}
	}
	if href == "" {
		return
	}
	if strings.Contains(rel, "alternate") && (strings.Contains(typ, "rss") || strings.Contains(typ, "atom")) {
		info.RSSHrefs = append(info.RSSHrefs, href)
	}
}

func applyPageMeta(n *xhtml.Node, info *pageInfo) {
	var prop, name, content string
	for _, a := range n.Attr {
		switch strings.ToLower(a.Key) {
		case "property":
			prop = strings.ToLower(strings.TrimSpace(a.Val))
		case "name":
			name = strings.ToLower(strings.TrimSpace(a.Val))
		case "content":
			content = strings.TrimSpace(a.Val)
		}
	}
	switch {
	case prop == "og:title" || name == "og:title":
		if info.Title == "" {
			info.Title = content
		}
	case prop == "og:image" || name == "og:image":
		if info.ImageURL == "" {
			info.ImageURL = content
		}
	case prop == "og:site_name":
		info.Author = content
	}
}

func attrValue(n *xhtml.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val, true
		}
	}
	return "", false
}

var (
	xiaoyuzhouPodcastRe = regexp.MustCompile(`/podcast/([A-Za-z0-9]+)`)
	xiaoyuzhouEpisodeRe = regexp.MustCompile(`/episode/([A-Za-z0-9]+)`)
)

func xiaoyuzhouPodcastID(raw string) (string, bool) {
	m := xiaoyuzhouPodcastRe.FindStringSubmatch(raw)
	if len(m) != 2 {
		return "", false
	}
	return m[1], true
}

// applyXiaoyuzhouNextData 从页面内嵌的 __NEXT_DATA__ 读取节目或单集标识。
// 小宇宙主页不声明 RSS，只能拿到 pid/标题等公开字段，RSS 仍需目录匹配。
func applyXiaoyuzhouNextData(info *pageInfo, raw string) {
	var doc struct {
		Props struct {
			PageProps struct {
				Podcast *struct {
					PID    string `json:"pid"`
					Title  string `json:"title"`
					Author string `json:"author"`
					Image  *struct {
						PicURL string `json:"picUrl"`
					} `json:"image"`
				} `json:"podcast"`
				Episode *struct {
					EID   string `json:"eid"`
					Title string `json:"title"`
				} `json:"episode"`
			} `json:"pageProps"`
		} `json:"props"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return
	}
	page := doc.Props.PageProps
	if page.Podcast != nil {
		info.XiaoyuzhouID = strings.TrimSpace(page.Podcast.PID)
		if t := strings.TrimSpace(page.Podcast.Title); t != "" {
			info.Title = t
		}
		if a := strings.TrimSpace(page.Podcast.Author); a != "" {
			info.Author = a
		}
		if page.Podcast.Image != nil && strings.TrimSpace(page.Podcast.Image.PicURL) != "" {
			info.ImageURL = strings.TrimSpace(page.Podcast.Image.PicURL)
		}
	}
	if page.Episode != nil && strings.TrimSpace(page.Episode.EID) != "" {
		info.EpisodeID = strings.TrimSpace(page.Episode.EID)
	}
}

// pageHasEpisodePath 判断页面地址是否为小宇宙单集。
func pageHasEpisodePath(raw string) bool {
	return xiaoyuzhouEpisodeRe.MatchString(raw)
}

func (srv *Server) handlePodcastDiscover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" || len([]rune(q)) > 200 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请输入有效的播客名称或主页链接"})
		return
	}
	discover := srv.discoverPodcasts
	if discover == nil {
		discover = defaultDiscoverPodcasts
	}
	items, err := discover(r.Context(), q)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (srv *Server) handleSpeakerMapping(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	sourceType := models.SourceType(strings.TrimSpace(r.FormValue("source_type")))
	sourceID := strings.TrimSpace(r.FormValue("source_id"))
	ver, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("transcript_version")))
	label := strings.TrimSpace(r.FormValue("speaker_label"))
	confirmed := strings.TrimSpace(r.FormValue("confirmed_name"))
	if err := srv.store.UpsertSpeakerMapping(r.Context(), sourceType, sourceID, ver, label, confirmed); err != nil {
		http.Error(w, "保存说话人映射失败："+err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/sources/"+string(sourceType)+"/"+sourceID+"?export_ok=1&export_msg="+url.QueryEscape("已更新说话人姓名映射"), http.StatusSeeOther)
}

// cleanShownotesText 把节目简介从 HTML 片段转为可读纯文本。
// 输出仍走 html/template 转义，因此不会把外部 HTML 当作可信内容执行。
func cleanShownotesText(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	replaced := strings.NewReplacer("<br>", "\\n", "<br/>", "\\n", "<br />", "\\n", "</p>", "\\n\\n", "</li>", "\\n", "<li>", "• ").Replace(raw)
	cleaned := html.UnescapeString(plainHTMLTagRe.ReplaceAllString(replaced, ""))
	lines := strings.Split(cleaned, "\\n")
	var out []string
	blank := 0
	for _, l := range lines {
		t := strings.TrimRight(l, " 	")
		if strings.TrimSpace(t) == "" {
			blank++
			if blank <= 1 {
				out = append(out, "")
			}
			continue
		}
		blank = 0
		out = append(out, t)
	}
	return strings.TrimSpace(strings.Join(out, "\\n"))
}

// plainHTMLTagRe 只用于把简介 HTML 片段转为纯文本。
var plainHTMLTagRe = regexp.MustCompile(`<[^>]+>`)

// ShownotesLink 是节目简介里原作者给出的链接。
// 只保留 http(s) 地址与锚文本，界面按普通文本渲染，不注入 HTML。
type ShownotesLink struct {
	Text string
	URL  string
}

var anchorTagRe = regexp.MustCompile(`(?is)<a\s+([^>]*)>(.*?)</a>`)
var anchorHrefRe = regexp.MustCompile(`(?i)href\s*=\s*["']([^"']+)["']`)

// ExtractShownotesLinks 从节目简介中提取原作者链接，最多 limit 条（limit<=0 时取 20）。
// 地址只接受 http(s)；同一地址只保留一次。
func ExtractShownotesLinks(raw string, limit int) []ShownotesLink {
	if limit <= 0 {
		limit = 20
	}
	var out []ShownotesLink
	seen := map[string]bool{}
	for _, m := range anchorTagRe.FindAllStringSubmatch(raw, -1) {
		href := anchorHrefRe.FindStringSubmatch(m[1])
		if len(href) != 2 {
			continue
		}
		target := strings.TrimSpace(html.UnescapeString(href[1]))
		if safehttp.ValidateURL(target) != nil || seen[target] {
			continue
		}
		text := strings.TrimSpace(html.UnescapeString(plainHTMLTagRe.ReplaceAllString(m[2], "")))
		if text == "" {
			text = target
		}
		seen[target] = true
		out = append(out, ShownotesLink{Text: truncateRunes(text, 120), URL: target})
		if len(out) >= limit {
			break
		}
	}
	return out
}
