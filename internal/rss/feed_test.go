package rss

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mmcdole/gofeed"
	"github.com/woyin/orangecast/internal/safehttp"
)

func TestValidateFeedURL(t *testing.T) {
	good := []string{"https://feed.example.com/x.xml", "http://localhost/feed"}
	for _, u := range good {
		if safehttp.ValidateURL(u) != nil {
			t.Errorf("%q 应通过校验", u)
		}
	}
	bad := []string{"ftp://x.com/feed", "file:///etc/passwd", "javascript:alert(1)", "://no-scheme"}
	for _, u := range bad {
		if safehttp.ValidateURL(u) == nil {
			t.Errorf("%q 应被拒绝", u)
		}
	}
}

func TestIsBlockedIP_PrivateAddresses(t *testing.T) {
	blocked := []string{"127.0.0.1", "10.0.0.1", "172.16.5.5", "192.168.1.1", "169.254.1.1", "::1", "fc00::1", "fe80::1", "0.0.0.0"}
	for _, ip := range blocked {
		if !safehttp.IsBlockedIP(net.ParseIP(ip)) {
			t.Errorf("%s 应被 SSRF 防护拦截", ip)
		}
	}
}

func TestIsBlockedIP_PublicAllowed(t *testing.T) {
	public := []string{"8.8.8.8", "1.1.1.1", "203.0.113.5"}
	for _, ip := range public {
		if safehttp.IsBlockedIP(net.ParseIP(ip)) {
			t.Errorf("%s 是公网 IP，不应被拦截", ip)
		}
	}
}

const sampleRSS = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>测试播客</title>
    <description>一个用于测试的播客</description>
    <item>
      <guid>ep-001</guid>
      <title>第一集</title>
      <description>第一集描述</description>
      <enclosure url="https://cdn.example.com/1.mp3" type="audio/mpeg" length="1024"/>
    </item>
    <item>
      <guid>ep-002</guid>
      <title>第二集</title>
      <description>第二集描述</description>
      <enclosure url="https://cdn.example.com/2.m4a" type="audio/mp4" length="2048"/>
    </item>
    <item>
      <guid/>
      <link>https://example.com/no-enclosure</link>
      <title>无音频条目</title>
      <description>没有音频应被跳过</description>
    </item>
  </channel>
</rss>`

// TestParseFeed 验证 parseFeed 把 gofeed.Feed 转换为领域模型：
// 播客元信息映射、含音频的条目保留、无音频条目跳过、GUID 回退 Link。
func TestParseFeed(t *testing.T) {
	fp := gofeed.NewParser()
	feed, err := fp.ParseString(sampleRSS)
	if err != nil {
		t.Fatalf("解析样例 RSS 失败: %v", err)
	}

	podcast, episodes, err := parseFeed(feed, "https://feed.example.com/pod.xml")
	if err != nil {
		t.Fatalf("parseFeed 失败: %v", err)
	}
	if podcast.Title != "测试播客" {
		t.Errorf("Title = %q, want 测试播客", podcast.Title)
	}
	if podcast.Description != "一个用于测试的播客" {
		t.Errorf("Description 不匹配: %q", podcast.Description)
	}
	if podcast.FeedURL != "https://feed.example.com/pod.xml" {
		t.Errorf("FeedURL = %q", podcast.FeedURL)
	}

	// 3 个条目，其中 2 个有音频，1 个无音频被跳过。
	if len(episodes) != 2 {
		t.Fatalf("应保留 2 个 episode，实际 %d", len(episodes))
	}
	if episodes[0].GUID != "ep-001" || episodes[0].Title != "第一集" {
		t.Errorf("episodes[0] 不匹配: %+v", episodes[0])
	}
	if episodes[0].AudioURL != "https://cdn.example.com/1.mp3" {
		t.Errorf("episodes[0].AudioURL = %q", episodes[0].AudioURL)
	}
	if episodes[1].AudioURL != "https://cdn.example.com/2.m4a" {
		t.Errorf("episodes[1].AudioURL = %q", episodes[1].AudioURL)
	}
}

// TestParseFeed_Image 验证 feed 含 image 时 ImageURL 被填充。
// 覆盖 parseFeed 中 feed.Image != nil 分支。
func TestParseFeed_Image(t *testing.T) {
	fp := gofeed.NewParser()
	feed, err := fp.ParseString(`<?xml version="1.0"?>
<rss version="2.0"><channel>
  <title>带封面播客</title>
  <image><url>https://cdn.example.com/cover.jpg</url></image>
</channel></rss>`)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	podcast, _, err := parseFeed(feed, "https://feed.example.com/pod.xml")
	if err != nil {
		t.Fatalf("parseFeed: %v", err)
	}
	if podcast.ImageURL != "https://cdn.example.com/cover.jpg" {
		t.Errorf("ImageURL = %q, want https://cdn.example.com/cover.jpg", podcast.ImageURL)
	}
}

// TestParseFeed_GUIDFallbackToLink 验证 GUID 为空时回退到 item.Link。
func TestParseFeed_GUIDFallbackToLink(t *testing.T) {
	xml := `<?xml version="1.0"?>
<rss version="2.0"><channel>
  <item>
    <link>https://example.com/ep</link>
    <enclosure url="https://cdn.example.com/a.mp3" type="audio/mpeg"/>
  </item>
</channel></rss>`
	fp := gofeed.NewParser()
	feed, err := fp.ParseString(xml)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	_, eps, err := parseFeed(feed, "https://feed.example.com/x")
	if err != nil {
		t.Fatalf("parseFeed 失败: %v", err)
	}
	if len(eps) != 1 || eps[0].GUID != "https://example.com/ep" {
		t.Fatalf("GUID 应回退 Link，实际 %+v", eps)
	}
}

// TestParseFeed_SkipItemsWithoutEnclosureAndGuid 验证无有效音频 URL 和无 GUID/Link 的条目被跳过。
func TestParseFeed_SkipItemsWithoutEnclosureAndGuid(t *testing.T) {
	xml := `<?xml version="1.0"?>
<rss version="2.0"><channel>
  <item>
    <title>非 http 音频</title>
    <enclosure url="ftp://cdn.example.com/a.mp3" type="audio/mpeg"/>
  </item>
  <item>
    <title>无 GUID 无 Link</title>
    <enclosure url="https://cdn.example.com/b.mp3" type="audio/mpeg"/>
  </item>
  <item>
    <guid>ok-001</guid>
    <title>正常条目</title>
    <enclosure url="https://cdn.example.com/c.mp3" type="audio/mpeg"/>
  </item>
</channel></rss>`
	fp := gofeed.NewParser()
	feed, err := fp.ParseString(xml)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	_, eps, err := parseFeed(feed, "https://feed.example.com/x")
	if err != nil {
		t.Fatalf("parseFeed 失败: %v", err)
	}
	if len(eps) != 1 || eps[0].GUID != "ok-001" {
		t.Fatalf("应仅保留 1 个正常条目，实际 %+v", eps)
	}
}

// TestParseFeed_PublishedDate 验证带 pubDate 的条目解析出 PublishedAt（RFC3339 UTC）。
func TestParseFeed_PublishedDate(t *testing.T) {
	xml := `<?xml version="1.0"?>
<rss version="2.0"><channel>
  <item>
    <guid>ep-1</guid>
    <pubDate>Wed, 01 Aug 2026 08:00:00 GMT</pubDate>
    <enclosure url="https://cdn.example.com/a.mp3" type="audio/mpeg"/>
  </item>
</channel></rss>`
	fp := gofeed.NewParser()
	feed, err := fp.ParseString(xml)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	_, eps, err := parseFeed(feed, "https://feed.example.com/x")
	if err != nil {
		t.Fatalf("parseFeed 失败: %v", err)
	}
	if len(eps) != 1 || eps[0].PublishedAt == nil {
		t.Fatalf("应解析出 PublishedAt，实际 %+v", eps)
	}
	// 应为 UTC RFC3339（08:00 GMT → 08:00Z）
	if *eps[0].PublishedAt != "2026-08-01T08:00:00Z" {
		t.Errorf("PublishedAt 应为 UTC RFC3339，实际 %q", *eps[0].PublishedAt)
	}
}

// TestFirstEnclosureURL 验证只接受 audio 类型或常见音频扩展名的 enclosure，
// 以及 item 无 enclosure 或类型不匹配时返回空串。
func TestFirstEnclosureURL(t *testing.T) {
	item := &gofeed.Item{Enclosures: []*gofeed.Enclosure{
		{URL: "https://cdn.example.com/skip.pdf", Type: "application/pdf"},
		{URL: "https://cdn.example.com/pod.wav", Type: "audio/x-wav"},
	}}
	if got := firstEnclosureURL(item); got != "https://cdn.example.com/pod.wav" {
		t.Errorf("应选中 wav 音频，实际 %q", got)
	}

	noAudio := &gofeed.Item{Enclosures: []*gofeed.Enclosure{
		{URL: "https://cdn.example.com/skip.pdf", Type: "application/pdf"},
	}}
	if got := firstEnclosureURL(noAudio); got != "" {
		t.Errorf("无音频应返回空串，实际 %q", got)
	}

	empty := &gofeed.Item{}
	if got := firstEnclosureURL(empty); got != "" {
		t.Errorf("空 item 应返回空串，实际 %q", got)
	}

	// 大写扩展名也应按后缀识别（inside 大小写归一化）。
	upper := &gofeed.Item{Enclosures: []*gofeed.Enclosure{
		{URL: "https://cdn.example.com/pod.MP3", Type: "audio/mpeg"},
	}}
	if got := firstEnclosureURL(upper); got != "https://cdn.example.com/pod.MP3" {
		t.Errorf("大写 .MP3 后缀应识别，实际 %q", got)
	}
}

// TestFetchFeed 验证 FetchFeed 完整路径：抓取、解析、校验音频 URL。
func TestFetchFeed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<?xml version="1.0"?>
<rss version="2.0"><channel>
  <title>测试播客</title>
  <item><guid>ep-1</guid><title>第一集</title>
    <enclosure url="https://cdn.example.com/1.mp3" type="audio/mpeg"/>
  </item>
</channel></rss>`))
	}))
	defer srv.Close()

	// 替换共享客户端为普通客户端（绕过 SSRF，指向测试服务器）
	origClient := feedClient
	feedClient = &http.Client{Timeout: 5 * time.Second}
	defer func() { feedClient = origClient }()

	podcast, eps, err := FetchFeed(srv.URL)
	if err != nil {
		t.Fatalf("FetchFeed: %v", err)
	}
	if podcast.Title != "测试播客" {
		t.Errorf("标题错误: %q", podcast.Title)
	}
	if len(eps) != 1 || eps[0].GUID != "ep-1" {
		t.Errorf("单集解析错误: %+v", eps)
	}
	if eps[0].AudioURL != "https://cdn.example.com/1.mp3" {
		t.Errorf("音频 URL 错误: %q", eps[0].AudioURL)
	}
}

// TestFetchFeed_InvalidURL 验证非法 URL 被拒绝。
func TestFetchFeed_InvalidURL(t *testing.T) {
	if _, _, err := FetchFeed("ftp://x.com/feed"); err == nil {
		t.Fatal("非 http(s) URL 应被拒绝")
	}
}

// TestFetchFeed_HTTPError 验证非 200 响应返回错误。
func TestFetchFeed_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	origClient := feedClient
	feedClient = &http.Client{Timeout: 5 * time.Second}
	defer func() { feedClient = origClient }()

	if _, _, err := FetchFeed(srv.URL); err == nil {
		t.Fatal("404 应返回错误")
	}
}

// TestFetchFeed_NetworkError 验证网络错误（连接失败）返回错误。
// 覆盖 FetchFeed 中 "抓取 feed" 错误分支。
func TestFetchFeed_NetworkError(t *testing.T) {
	// 关闭的服务器 → 连接被拒绝 → feedClient.Get 报错
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()

	origClient := feedClient
	feedClient = &http.Client{Timeout: 5 * time.Second}
	defer func() { feedClient = origClient }()

	if _, _, err := FetchFeed(url); err == nil {
		t.Fatal("网络错误应返回错误")
	}
}

// TestFetchFeed_ParseError 验证响应非 XML 时解析失败返回错误。
// 覆盖 FetchFeed 中 "解析 feed" 错误分支。
func TestFetchFeed_ParseError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("this is not xml"))
	}))
	defer srv.Close()

	origClient := feedClient
	feedClient = &http.Client{Timeout: 5 * time.Second}
	defer func() { feedClient = origClient }()

	if _, _, err := FetchFeed(srv.URL); err == nil {
		t.Fatal("非 XML 响应应解析失败返回错误")
	}
}

func TestParseShownotesChapters(t *testing.T) {
	desc := "<p>本期看点：<br/>00:00 开场介绍<br/>- [12:30] 核心架构演进<br/>01:05:15 总结与书单推荐<br/>99:99 非法时间</p>"
	chapters := ParseShownotesChapters(desc)
	if len(chapters) != 3 {
		t.Fatalf("期望提取 3 个章节，实际 %d: %+v", len(chapters), chapters)
	}
	if chapters[0].StartSeconds != 0 || chapters[1].StartSeconds != 750 || chapters[2].StartSeconds != 3915 || chapters[1].Title != "核心架构演进" {
		t.Errorf("章节解析不匹配: %+v", chapters)
	}
	if ParseShownotesChapters("") != nil {
		t.Error("空简介应返回 nil")
	}
}

const podcastChaptersFeed = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:podcast="https://podcastindex.org/namespace/1.0">
  <channel>
    <title>章节测试</title>
    <item>
      <guid>ep-ch-1</guid>
      <title>带章节 JSON 的一集</title>
      <description>00:00 简介时间轴</description>
      <enclosure url="https://cdn.example.com/ch1.mp3" type="audio/mpeg" length="10"/>
      <podcast:chapters url="https://cdn.example.com/ch1-chapters.json" type="application/json+chapters"/>
    </item>
    <item>
      <guid>ep-ch-2</guid>
      <title>只有简介时间轴的一集</title>
      <description>&lt;p&gt;00:00 开场&lt;br/&gt;05:00 正题&lt;/p&gt;</description>
      <enclosure url="https://cdn.example.com/ch2.mp3" type="audio/mpeg" length="10"/>
    </item>
  </channel>
</rss>`

func TestParseFeed_ChaptersURLAndShownotesFallback(t *testing.T) {
	feed, err := gofeed.NewParser().ParseString(podcastChaptersFeed)
	if err != nil {
		t.Fatal(err)
	}
	_, episodes, err := parseFeed(feed, "https://feed.example.com/ch.xml")
	if err != nil || len(episodes) != 2 {
		t.Fatalf("parseFeed: %v %d", err, len(episodes))
	}
	if episodes[0].ChaptersURL != "https://cdn.example.com/ch1-chapters.json" {
		t.Errorf("应记录 Podcasting 2.0 章节地址，got %q", episodes[0].ChaptersURL)
	}
	if len(episodes[0].Chapters) != 0 {
		t.Errorf("声明的节目章节地址应优先进入回补: %+v", episodes[0].Chapters)
	}
	// 未声明章节 JSON 时，订阅阶段先用简介时间轴回退，章节立即可见。
	if episodes[1].ChaptersURL != "" || len(episodes[1].Chapters) != 2 {
		t.Errorf("简介回退章节: url=%q chapters=%+v", episodes[1].ChaptersURL, episodes[1].Chapters)
	}
	if episodes[1].Chapters[0].Source != "shownotes" {
		t.Errorf("回退章节应标注来源 shownotes: %+v", episodes[1].Chapters[0])
	}
	for _, tag := range []string{`<podcast:chapters url=""/>`, `<podcast:chapters url="ftp://example.com/chapters"/>`} {
		feed, err := gofeed.NewParser().ParseString(strings.Replace(podcastChaptersFeed, `<podcast:chapters url="https://cdn.example.com/ch1-chapters.json" type="application/json+chapters"/>`, tag, 1))
		if err != nil || chaptersURL(feed.Items[0]) != "" {
			t.Fatalf("应忽略无效章节声明 %q: %v", tag, err)
		}
	}
}

func TestParseChaptersJSON(t *testing.T) {
	raw := []byte(`{"version":"1.2.0","chapters":[
		{"startTime":0,"title":"开场"},
		{"startTime":90.5,"endTime":120,"title":"嘉宾"},
		{"startTime":120,"title":"总结"}
	]}`)
	got, err := ParseChaptersJSON(raw, 300)
	if err != nil || len(got) != 3 {
		t.Fatalf("ParseChaptersJSON: %+v %v", got, err)
	}
	if got[0].StartSeconds != 0 || got[0].EndSeconds == nil || *got[0].EndSeconds != 90.5 {
		t.Errorf("第一章结束时间应取下章起点: %+v", got[0])
	}
	if got[1].EndSeconds == nil || *got[1].EndSeconds != 120 {
		t.Errorf("显式 endTime 应保留: %+v", got[1])
	}
	if got[2].EndSeconds == nil || *got[2].EndSeconds != 300 {
		t.Errorf("最后一章应补齐到音频时长: %+v", got[2])
	}
	if got[0].Version != "1.2.0" || got[0].Source != "podcast_chapters_json" {
		t.Errorf("版本与来源应保留: %+v", got[0])
	}

	// 时长未知时，最后一章不能凭空造出结束时间。
	noDuration, err := ParseChaptersJSON(raw, 0)
	if err != nil || len(noDuration) != 3 || noDuration[1].EndSeconds == nil || noDuration[2].EndSeconds != nil {
		t.Fatalf("时长未知: %+v %v", noDuration, err)
	}

	bounded, err := ParseChaptersJSON([]byte(`{"chapters":[{"title":"缺起点"},{"startTime":12,"endTime":90,"title":"保留"},{"startTime":60,"title":"越界"}]}`), 60)
	if err != nil || len(bounded) != 1 || bounded[0].Title != "保留" || bounded[0].EndSeconds == nil || *bounded[0].EndSeconds != 60 {
		t.Fatalf("章节边界不符: %+v %v", bounded, err)
	}
	oversize := []byte(`{"chapters":[` + strings.Repeat(`{"startTime":0,"title":"重复"},`, maxChaptersCount) + `{"startTime":1,"title":"终章"}]}`)
	if _, err := ParseChaptersJSON(oversize, 60); err == nil {
		t.Error("超过章节数量上限应失败")
	}

	for name, bad := range map[string][]byte{
		"空":       nil,
		"非法 JSON": []byte("{not json"),
		"无章节":     []byte(`{"chapters":[]}`),
		"全无标题":    []byte(`{"chapters":[{"startTime":0}]}`),
		"负起点":     []byte(`{"chapters":[{"startTime":-5,"title":"x"}]}`),
	} {
		if _, err := ParseChaptersJSON(bad, 100); err == nil {
			t.Errorf("%s 应报错", name)
		}
	}
}

func TestRefreshEpisodeChapters_PrefersRSSThenFallsBack(t *testing.T) {
	var chaptersHits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.json":
			chaptersHits++
			_, _ = w.Write([]byte(`{"version":"1.0","chapters":[{"startTime":0,"title":"节目方章节"}]}`))
		case "/broken.json":
			_, _ = w.Write([]byte(`<html>not json</html>`))
		case "/too-large.json":
			_, _ = w.Write([]byte(strings.Repeat(" ", maxChaptersSize+1)))
		case "/truncated.json":
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("{"))
		case "/missing.json":
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	// 与 TestFetchFeed 一致：替换共享客户端指向测试服务器（真实生产客户端会拦截私有地址）。
	origClient := feedClient
	feedClient = &http.Client{Timeout: 5 * time.Second}
	defer func() { feedClient = origClient }()

	chapters, source, err := RefreshEpisodeChapters(t.Context(), ts.URL+"/ok.json", "00:00 简介章节", 120)
	if err != nil || source != "podcast_chapters_json" || len(chapters) != 1 || chapters[0].Title != "节目方章节" {
		t.Fatalf("章节 JSON 优先: %+v %s %v", chapters, source, err)
	}
	if chaptersHits != 1 {
		t.Errorf("章节 JSON 应只抓取一次，got %d", chaptersHits)
	}

	// 章节 JSON 损坏或缺失时回退简介时间轴，并返回回退原因（不谎称命中）。
	for _, path := range []string{"/broken.json", "/missing.json"} {
		chapters, source, err := RefreshEpisodeChapters(t.Context(), ts.URL+path, "00:00 开场\n05:00 正题", 600)
		if source != "shownotes" || len(chapters) != 2 {
			t.Fatalf("%s 应回退简介时间轴: %+v %s", path, chapters, source)
		}
		if err == nil {
			t.Errorf("%s 应同时报告章节 JSON 失败原因", path)
		}
		if chapters[0].EndSeconds == nil || *chapters[0].EndSeconds != 300 {
			t.Errorf("回退章节应有边界: %+v", chapters[0])
		}
	}

	for _, target := range []string{"ftp://example.com/chapters", ts.URL + "/too-large.json", ts.URL + "/truncated.json"} {
		if _, err := FetchChaptersJSON(t.Context(), target); err == nil {
			t.Errorf("不应接受章节响应: %s", target)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := FetchChaptersJSON(canceled, ts.URL+"/ok.json"); !errors.Is(err, context.Canceled) {
		t.Errorf("取消应结束 HTTP 请求: %v", err)
	}
	fallback, source, err := RefreshEpisodeChapters(t.Context(), "", "00:00 只有简介", 120)
	if len(fallback) != 1 || source != chapterSourceNote || err != nil {
		t.Fatalf("仅简介的回退结果: %+v %q %v", fallback, source, err)
	}
	// 未声明章节地址且简介无时间轴：不产生章节，也不报错。
	empty, source, err := RefreshEpisodeChapters(t.Context(), "", "本期没有时间轴", 0)
	if len(empty) != 0 || source != "" || err != nil {
		t.Fatalf("无章节: %+v %q %v", empty, source, err)
	}

	// 章节地址不可达且简介也没有时间轴：明确失败，不返回空章节冒充成功。
	if _, _, err := RefreshEpisodeChapters(t.Context(), ts.URL+"/missing.json", "", 0); err == nil {
		t.Error("章节 JSON 失败且无回退时应报错")
	}
}
