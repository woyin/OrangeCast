package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/linkimport"
	"github.com/woyin/orangecast/internal/models"
)

// 这些用例覆盖站内关键词检索与节目主页解析的边界：
// HTML 解析、相对链接、重定向、目录精确匹配、不存在的 RSS 明确失败。
// 全部走 httptest 夹具，不访问外部网络。

func TestDiscoverPodcastsWith_RelativeRSSLinkResolved(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			// 相对 href + 大写 rel/type：解析器必须按 HTML 语义处理。
			_, _ = w.Write([]byte(`<html><head><title>相对链接播客</title>
<meta property="og:image" content="/img/cover.png">
<link rel="Alternate" type="Application/RSS+XML" href="../feeds/pod.xml"></head><body></body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	items, err := discoverPodcastsWith(t.Context(), ts.URL+"/page", ts.Client(), "http://127.0.0.1:1/unused", nil)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("期望 1 条结果: %+v", items)
	}
	if items[0].FeedURL != ts.URL+"/feeds/pod.xml" {
		t.Errorf("相对链接应相对最终 URL 解析: %q", items[0].FeedURL)
	}
	if items[0].Title != "相对链接播客" {
		t.Errorf("标题: %q", items[0].Title)
	}
}

func TestDiscoverPodcastsWith_RedirectUsesFinalURLForRelativeLinks(t *testing.T) {
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, ts.URL+"/sub/podcast", http.StatusFound)
		case "/sub/podcast":
			_, _ = w.Write([]byte(`<html><head><title>重定向播客</title>
<link rel="alternate" type="application/rss+xml" href="rss.xml"></head></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	items, err := discoverPodcastsWith(t.Context(), ts.URL+"/start", ts.Client(), "http://127.0.0.1:1/unused", nil)
	if err != nil || len(items) != 1 {
		t.Fatalf("discover after redirect: %+v %v", items, err)
	}
	if items[0].FeedURL != ts.URL+"/sub/rss.xml" {
		t.Errorf("相对链接应相对重定向后的地址: %q", items[0].FeedURL)
	}
}

func TestDiscoverPodcastsWith_TooManyRedirectsFails(t *testing.T) {
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 自循环重定向：客户端必须报错，而不是无限跟随。
		http.Redirect(w, r, ts.URL+"/loop", http.StatusFound)
	}))
	defer ts.Close()

	// 限制为 2 跳，模拟生产 safehttp 客户端的行为。
	client := ts.Client()
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 2 {
			return http.ErrUseLastResponse
		}
		return nil
	}
	if _, err := discoverPodcastsWith(t.Context(), ts.URL+"/loop", client, "http://127.0.0.1:1/unused", nil); err == nil {
		t.Fatal("重定向超限应明确失败")
	}
}

func TestDiscoverPodcastsWith_NoRSSAndNoMatchFails(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/plain":
			_, _ = w.Write([]byte(`<html><head><title>一个没有 RSS 的页面</title></head><body>内容</body></html>`))
		case "/search":
			// 目录返回同名以外的不相关节目：不得伪称命中。
			_, _ = w.Write([]byte(`{"results":[{"collectionName":"另一个完全不同的节目","artistName":"别人","feedUrl":"https://feed.example.com/other.xml"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	if _, err := discoverPodcastsWith(t.Context(), ts.URL+"/plain", ts.Client(), ts.URL+"/search", nil); err == nil {
		t.Fatal("没有 RSS 且目录无同名节目时应失败，而不是返回无关结果")
	}
}

func TestDiscoverPodcastsWith_ExactTitleMatchFromDirectory(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pod":
			// 小宇宙节目页：标题带站点后缀，页面不声明 RSS。
			_, _ = w.Write([]byte(`<html><head><title>商业就是这样 - 小宇宙 - 听播客，上小宇宙</title></head></html>`))
		case "/search":
			_, _ = w.Write([]byte(`{"results":[
				{"collectionName":"商业就是这样的话","artistName":"别人","feedUrl":"https://feed.example.com/wrong.xml"},
				{"collectionName":"商业就是这样","artistName":"有知有行","feedUrl":"https://feed.example.com/biz.xml"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	items, err := discoverPodcastsWith(t.Context(), ts.URL+"/pod", ts.Client(), ts.URL+"/search", nil)
	if err != nil || len(items) != 1 {
		t.Fatalf("精确匹配: %+v %v", items, err)
	}
	if items[0].FeedURL != "https://feed.example.com/biz.xml" || items[0].Title != "商业就是这样" {
		t.Errorf("应命中标题完全一致的节目: %+v", items[0])
	}
}

func TestDiscoverPodcastsWith_XiaoyuzhouPageAndEpisode(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/podcast/abc123":
			_, _ = w.Write([]byte(`<html><head><title>故事FM</title></head><body>
<script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"podcast":{"pid":"abc123","title":"故事FM","author":"主播","image":{"picUrl":"https://img.example.com/c.png"}}}}}</script>
</body></html>`))
		case "/episode/xyz789":
			_, _ = w.Write([]byte(`<html><head><title>某一集</title></head><body></body></html>`))
		case "/search":
			_, _ = w.Write([]byte(`{"results":[{"collectionName":"故事FM","artistName":"主播","feedUrl":"https://feeds.example.com/story.xml"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	podItems, err := discoverPodcastsWith(t.Context(), ts.URL+"/podcast/abc123", ts.Client(), ts.URL+"/search", nil)
	if err != nil || len(podItems) != 1 {
		t.Fatalf("节目主页: %+v %v", podItems, err)
	}
	if podItems[0].FeedURL != "https://feeds.example.com/story.xml" {
		t.Errorf("应通过精确标题匹配得到 RSS: %+v", podItems[0])
	}
	if !strings.Contains(podItems[0].SourceHint, "精确匹配") {
		t.Errorf("来源说明应说明匹配方式: %q", podItems[0].SourceHint)
	}

	epItems, err := discoverPodcastsWith(t.Context(), ts.URL+"/episode/xyz789", ts.Client(), ts.URL+"/search", nil)
	if err != nil || len(epItems) == 0 {
		t.Fatalf("单集链接: %+v %v", epItems, err)
	}
	if epItems[0].EpisodeLink != ts.URL+"/episode/xyz789" {
		t.Errorf("单集链接应原样带入导入入口: %+v", epItems[0])
	}
}

func TestNormalizePodcastTitle(t *testing.T) {
	cases := map[string]string{
		"商业就是这样 - 小宇宙 - 听播客，上小宇宙": "商业就是这样",
		"  知行 小酒馆 | 小宇宙":          "知行小酒馆",
		"《反脆弱》":                   "反脆弱",
		"":                        "",
	}
	for in, want := range cases {
		if got := normalizePodcastTitle(in); got != want {
			t.Errorf("normalize(%q)=%q, want %q", in, got, want)
		}
	}
	if normalizePodcastTitle("故事FM") != normalizePodcastTitle("故事 fm") {
		t.Error("大小写与空白差异不应影响同名判断")
	}
}

// TestDiscoverPodcastsWith_KeywordSearchReturnsDirectoryItems 覆盖站内关键词检索：
// 输入不是链接时走公开目录，且不把空 feed 的结果当作命中。
func TestDiscoverPodcastsWith_KeywordSearchReturnsDirectoryItems(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			http.NotFound(w, r)
			return
		}
		if got := r.URL.Query().Get("term"); got != "知行小酒馆" {
			t.Errorf("term=%q", got)
		}
		_, _ = w.Write([]byte(`{"results":[
			{"collectionName":"知行小酒馆","artistName":"有知有行","feedUrl":"https://feed.example.com/zx.xml","artworkUrl100":"https://img.example.com/zx.jpg"},
			{"collectionName":"没有订阅地址","artistName":"某人","feedUrl":""}]}`))
	}))
	defer ts.Close()

	items, err := discoverPodcastsWith(t.Context(), "知行小酒馆", ts.Client(), ts.URL+"/search", nil)
	if err != nil || len(items) != 1 {
		t.Fatalf("关键词检索: %+v %v", items, err)
	}
	if items[0].FeedURL != "https://feed.example.com/zx.xml" || items[0].Author != "有知有行" {
		t.Errorf("目录结果: %+v", items[0])
	}
	if items[0].SourceHint == "" {
		t.Error("目录结果应说明来源")
	}
}

// TestDiscoverPodcastsWith_DirectoryHTTPErrorFails 覆盖目录不可用时的明确失败。
func TestDiscoverPodcastsWith_DirectoryHTTPErrorFails(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer ts.Close()
	if _, err := discoverPodcastsWith(t.Context(), "任意播客", ts.Client(), ts.URL, nil); err == nil {
		t.Fatal("目录 502 应明确失败")
	}
}

// TestDiscoverPodcastsWith_PageHTTPErrorFails 覆盖主页不可用时的明确失败。
func TestDiscoverPodcastsWith_PageHTTPErrorFails(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer ts.Close()
	if _, err := discoverPodcastsWith(t.Context(), ts.URL+"/missing", ts.Client(), ts.URL+"/search", nil); err == nil {
		t.Fatal("页面 404 应明确失败")
	}
}

// TestUploadLink_PreservesMetadataAndRollsBackOnFailure 覆盖链接导入的两条契约：
// 成功时保留作者/节目说明/封面/原始来源 URL；落盘或元数据保存失败后不留半成品记录。
func TestUploadLink_PreservesMetadataAndRollsBackOnFailure(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "import-meta@example.com", "password123")
	ctx := t.Context()

	srv.importLink = func(context.Context, string) (*linkimport.Result, error) {
		f, err := os.CreateTemp(t.TempDir(), "imp-*.m4a")
		if err != nil {
			return nil, err
		}
		_, _ = f.WriteString("audio")
		f.Close()
		return &linkimport.Result{
			Path: f.Name(), Title: "深度对谈", Description: "本期书单与链接", Author: "知行小酒馆",
			ThumbnailURL: "https://img.example.com/cover.jpg",
			SourceURL:    "https://www.xiaoyuzhoufm.com/episode/xyz",
			Filename:     "深度对谈.m4a", ContentType: "audio/mp4", Size: 5,
		}, nil
	}
	rec := postForm(t, srv, cookie, "/uploads/link", "url=https://www.xiaoyuzhoufm.com/episode/xyz")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("导入应重定向到来源页: %d %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	id := strings.TrimPrefix(loc, "/sources/upload/")
	up, err := srv.store.GetUploadByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if up.Author != "知行小酒馆" || up.Description != "本期书单与链接" ||
		up.ThumbnailURL != "https://img.example.com/cover.jpg" ||
		up.SourceURL != "https://www.xiaoyuzhoufm.com/episode/xyz" {
		t.Fatalf("导入元数据未保留: %+v", up)
	}

	// 详情页展示原始来源链接与简介，且 HTML 被转义而非执行。
	detail := doWithCookie(srv, cookie, http.MethodGet, "/sources/upload/"+id)
	if detail.Code != http.StatusOK || !strings.Contains(detail.Body.String(), "https://www.xiaoyuzhoufm.com/episode/xyz") {
		t.Fatalf("详情页应显示原始来源: %d", detail.Code)
	}

	// 落盘失败：删除刚创建的上传记录，不留下指向空文件的记录。
	srv.importLink = func(context.Context, string) (*linkimport.Result, error) {
		return &linkimport.Result{
			Path: "/nonexistent/does-not-exist.m4a", Title: "坏文件",
			Filename: "坏文件.m4a", ContentType: "audio/mp4", Size: 5,
		}, nil
	}
	before, _ := srv.store.ListUploads(ctx)
	bad := postForm(t, srv, cookie, "/uploads/link", "url=https://example.com/ep.m4a")
	if bad.Code != http.StatusOK || !strings.Contains(bad.Body.String(), "读取导入的音频失败") {
		t.Fatalf("读取失败应渲染错误: %d", bad.Code)
	}
	after, _ := srv.store.ListUploads(ctx)
	if len(after) != len(before) {
		t.Fatalf("失败导入不应留下上传记录: before=%d after=%d", len(before), len(after))
	}
}

// TestUploadNew_PrefillsLinkFromDiscover 覆盖发现页到导入页的链接带入：
// 合法 URL 带入输入框，非法值不带入。
func TestUploadNew_PrefillsLinkFromDiscover(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "prefill@example.com", "password123")

	ok := doWithCookie(srv, cookie, http.MethodGet, "/uploads/new?url="+url.QueryEscape("https://www.xiaoyuzhoufm.com/episode/abc"))
	if ok.Code != http.StatusOK || !strings.Contains(ok.Body.String(), "https://www.xiaoyuzhoufm.com/episode/abc") {
		t.Fatalf("应带入单集链接: %d", ok.Code)
	}
	bad := doWithCookie(srv, cookie, http.MethodGet, "/uploads/new?url="+url.QueryEscape("javascript:alert(1)"))
	if bad.Code != http.StatusOK || strings.Contains(bad.Body.String(), "javascript:alert(1)") {
		t.Fatalf("非法链接不应带入: %d", bad.Code)
	}
}

// TestPodcastDetail_ShowsEpisodeMetadata 覆盖播客详情页的未加工元数据与章节预览。
func TestPodcastDetail_ShowsEpisodeMetadata(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "pod-detail@example.com", "password123")
	ctx := t.Context()

	pod, err := srv.store.CreatePodcast(ctx, "https://feed.example.com/meta.xml", "元数据播客", "", "")
	if err != nil {
		t.Fatal(err)
	}
	end := 300.0
	if _, err := srv.store.MergeEpisodes(ctx, pod.ID, []models.Episode{{
		GUID: "g-meta", Title: "带章节的一集",
		Description: "<p>节目简介：本期聊了 <b>很多</b> 内容</p>",
		AudioURL:    "https://cdn.example.com/meta.mp3",
		Chapters: []models.ShownotesChapter{
			{Title: "开场", StartSeconds: 0, EndSeconds: &end, Source: "podcast_chapters_json", Version: "1.0"},
		},
		ChaptersURL: "https://cdn.example.com/meta-chapters.json",
	}}); err != nil {
		t.Fatal(err)
	}

	rec := doWithCookie(srv, cookie, http.MethodGet, "/podcasts/"+pod.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("详情页: %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"节目原始简介", "节目简介：本期聊了", "开场", "https://cdn.example.com/meta.mp3"} {
		if !strings.Contains(body, want) {
			t.Errorf("详情页缺少 %q", want)
		}
	}
}

// TestExtractShownotesLinks 覆盖简介原始链接提取：只保留 http(s)，丢弃 javascript: 等危险地址，
// 同一地址只出现一次，锚文本被去标签。
func TestExtractShownotesLinks(t *testing.T) {
	raw := `<p>本期书单：<a href="https://book.example.com/a">《反脆弱》</a>
	<a href='http://shop.example.com/b'>购买链接</a>
	<a href="javascript:alert(1)">坏链接</a>
	<a href="https://book.example.com/a">重复</a>
	<a href="http://shop.example.com/c"></a></p>`
	links := ExtractShownotesLinks(raw, 10)
	// 合法地址 3 条（重复的 a 只保留一次，javascript: 被丢弃）。
	if len(links) != 3 {
		t.Fatalf("应保留 3 个合法且不重复的链接: %+v", links)
	}
	if links[0].Text != "《反脆弱》" || links[0].URL != "https://book.example.com/a" {
		t.Errorf("首个链接: %+v", links[0])
	}
	// 锚文本为空时退化为地址本身，避免出现无法辨认的空链接。
	if links[2].Text != "http://shop.example.com/c" || links[2].URL != "http://shop.example.com/c" {
		t.Errorf("空锚文本应回退为地址: %+v", links[2])
	}
	for _, l := range links {
		if strings.HasPrefix(l.URL, "javascript:") {
			t.Errorf("危险协议不应保留: %+v", l)
		}
	}
	if got := ExtractShownotesLinks("没有链接的简介", 5); len(got) != 0 {
		t.Errorf("无链接时应为空: %+v", got)
	}
}

// TestSourceDetail_ShownotesLinksAndEscaping 覆盖详情页对简介原始链接的安全呈现：
// 链接可点，HTML 被转义成文本而不是执行。
func TestSourceDetail_ShownotesLinksAndEscaping(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "shownotes-links@example.com", "password123")
	ctx := t.Context()

	pod, err := srv.store.CreatePodcast(ctx, "https://feed.example.com/links.xml", "链接播客", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.MergeEpisodes(ctx, pod.ID, []models.Episode{{
		GUID:        "g-links",
		Title:       "带链接的一集",
		Description: `<p>本期书单<a href="https://book.example.com/a">《反脆弱》</a><script>alert(1)</script></p>`,
		AudioURL:    "https://cdn.example.com/links.mp3",
	}}); err != nil {
		t.Fatal(err)
	}
	eps, err := srv.store.ListEpisodes(ctx, pod.ID)
	if err != nil || len(eps) != 1 {
		t.Fatalf("单集: %+v %v", eps, err)
	}
	rec := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/"+eps[0].ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("详情页: %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "https://book.example.com/a") || !strings.Contains(body, "《反脆弱》") {
		t.Error("简介原始链接应保留")
	}
	if strings.Contains(body, "<script>alert(1)</script>") {
		t.Error("简介 HTML 必须被转义，不能原样输出")
	}
}
