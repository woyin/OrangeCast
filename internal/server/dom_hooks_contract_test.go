package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/store"
	"golang.org/x/net/html"
)

// 本文件固定前端 DOM 钩子的「渲染结果」契约：按真实路由渲染页面，用
// golang.org/x/net/html 的解析树（html.Parse）检查钩子与作用域。
//
// 契约要点：
//   - 钩子必须由实际渲染出来的元素提供，{{if}}/{{range}} 未命中的分支不算提供者；
//   - 常驻播放坞、听后整理、录音面板与导航反馈必须在 #page-view 之外：
//     客户端导航只替换 #page-view，放在里面会被整段换掉；
//   - 页面级钩子必须在 #page-view 内的脚本取用作用域里（.transcript 里的 .seg、
//     侧栏分组里的 .nav-menu-panel a、#listening-queue 自身的 data-csrf）；
//   - 关键脚本必须由渲染出的页面真实加载，替代原先对脚本源码的文本反查。
//
// 覆盖路由与分支：/dashboard（shell 与首页整理提醒表单）、
// /sources/episode/{id}（有原音、无原音两个分支）、/sources/episode/{id}/dj、
// /listening-queue、/listening-reflections（草稿分支）、/voice-notes（含真实草稿）。
//
// 脚本运行时行为由真实浏览器验证；本文件只证明渲染出的 DOM 与脚本加载。

// domTree 用标准解析器建立 DOM 树，因此 void 元素（input、meta 等）与浏览器
// 隐式闭合都按浏览器规则处理。
func domTree(t *testing.T, body string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("解析渲染结果失败: %v", err)
	}
	return doc
}

// domAttr 读取元素属性值。
func domAttr(node *html.Node, name string) string {
	for _, attr := range node.Attr {
		if attr.Key == name {
			return attr.Val
		}
	}
	return ""
}

// domHasAttr 判断属性存在。
func domHasAttr(node *html.Node, name string) bool {
	for _, attr := range node.Attr {
		if attr.Key == name {
			return true
		}
	}
	return false
}

// domHasClass 判断 class 是否含完整 token。
func domHasClass(node *html.Node, token string) bool {
	for _, class := range strings.Fields(domAttr(node, "class")) {
		if class == token {
			return true
		}
	}
	return false
}

// domFind 返回后代中第一个满足条件的元素（不含 root 自身）。
func domFind(root *html.Node, match func(*html.Node) bool) *html.Node {
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode && match(child) {
			return child
		}
		if found := domFind(child, match); found != nil {
			return found
		}
	}
	return nil
}

// domFindAll 返回后代中全部满足条件的元素（不含 root 自身）。
func domFindAll(root *html.Node, match func(*html.Node) bool) []*html.Node {
	var out []*html.Node
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode && match(child) {
			out = append(out, child)
		}
		out = append(out, domFindAll(child, match)...)
	}
	return out
}

// domByID 返回指定 id 的全部元素。
func domByID(doc *html.Node, id string) []*html.Node {
	return domFindAll(doc, func(node *html.Node) bool { return domAttr(node, "id") == id })
}

// domHasAncestor 判断 node 是否位于 ancestor 之内（含自身）。
func domHasAncestor(node, ancestor *html.Node) bool {
	for current := node; current != nil; current = current.Parent {
		if current == ancestor {
			return true
		}
	}
	return false
}

// domDescribe 把元素写成失败信息里的可读形式。
func domDescribe(node *html.Node) string {
	label := "<" + node.Data
	if id := domAttr(node, "id"); id != "" {
		label += " id=" + id
	}
	if class := domAttr(node, "class"); class != "" {
		label += " class=" + class
	}
	return label + ">"
}

// domSingle 要求恰好一个元素；缺失时按「路由、脚本、钩子」报错。
func domSingle(t *testing.T, doc *html.Node, id, script, route, why string) *html.Node {
	t.Helper()
	found := domByID(doc, id)
	if len(found) != 1 {
		t.Fatalf("%s 渲染结果中 id=%q 的元素有 %d 个，期望 1 个（%s）\n  脚本：%s", route, id, len(found), why, script)
	}
	return found[0]
}

// domRequireAttr 要求元素带属性。
func domRequireAttr(t *testing.T, node *html.Node, name, script, route, why string) {
	t.Helper()
	if !domHasAttr(node, name) {
		t.Errorf("%s 的 %s 缺少属性 %q（%s）\n  脚本：%s", route, domDescribe(node), name, why, script)
	}
}

// domRequireClass 要求元素带完整 class token。
func domRequireClass(t *testing.T, node *html.Node, token, script, route, why string) {
	t.Helper()
	if !domHasClass(node, token) {
		t.Errorf("%s 的 %s 缺少 class %q（%s）\n  脚本：%s", route, domDescribe(node), token, why, script)
	}
}

// domRequireScript 要求页面真实加载了该脚本。
func domRequireScript(t *testing.T, doc *html.Node, route, src string) {
	t.Helper()
	if domFind(doc, func(node *html.Node) bool { return node.Data == "script" && domAttr(node, "src") == src }) == nil {
		t.Errorf("%s 没有加载 %s；该页面的脚本不会运行", route, src)
	}
}

// domRequireOutside 要求钩子不在 #page-view 内：客户端导航会整段替换内容区。
func domRequireOutside(t *testing.T, doc *html.Node, node *html.Node, script, route, why string) {
	t.Helper()
	pageView := domSingle(t, doc, "page-view", "static/app-navigation.js", route, "客户端导航替换的内容区")
	if domHasAncestor(node, pageView) {
		t.Errorf("%s 的 %s 在 #page-view 内；切页时会被整段替换（%s）\n  脚本：%s", route, domDescribe(node), why, script)
	}
}

// domRequireWithin 要求钩子在给定作用域内。
func domRequireWithin(t *testing.T, node, scope *html.Node, script, route, why string) {
	t.Helper()
	if !domHasAncestor(node, scope) {
		t.Errorf("%s 的 %s 不在 %s 内（%s）\n  脚本：%s", route, domDescribe(node), domDescribe(scope), why, script)
	}
}

// domShellScripts 是 layout 在每页加载的脚本；契约要求它们真实出现在渲染结果里。
var domShellScripts = []string{
	"/static/nav-menu.js",
	"/static/app-navigation.js",
	"/static/listening-session.js",
	"/static/listening-reflections.js",
	"/static/voice-notes.js",
}

// domShellIDs 是常驻面板里必须存在于 #page-view 之外的 id。
var domShellIDs = []struct {
	id     string
	script string
	why    string
}{
	{"navigation-feedback", "static/app-navigation.js", "导航反馈条"},
	{"listening-shell", "static/listening-session.js", "常驻播放坞容器"},
	{"reflection-editor", "static/listening-reflections.js", "听后整理草稿面板"},
	{"reflection-prompt", "static/listening-reflections.js", "听完后的轻提示"},
	{"voice-recorder", "static/voice-notes.js", "语音笔记草稿面板"},
}

// domSeedEpisode 建一个播客与一集，返回单集 id。audioURL 为空表示没有可播原音。
func domSeedEpisode(t *testing.T, srv *Server, guid, title, audioURL string, published *string) string {
	t.Helper()
	podcast, err := srv.store.CreatePodcast(t.Context(), "https://"+guid+".example.com/feed.xml", title+"播客", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.MergeEpisodes(t.Context(), podcast.ID, []models.Episode{{GUID: guid, Title: title, AudioURL: audioURL, PublishedAt: published}}); err != nil {
		t.Fatal(err)
	}
	episodes, err := srv.store.ListEpisodes(t.Context(), podcast.ID)
	if err != nil || len(episodes) != 1 {
		t.Fatalf("读取单集失败: %v", err)
	}
	return episodes[0].ID
}

// domRender 登录后渲染指定路由，返回解析树。
func domRender(t *testing.T, srv *Server, cookie *http.Cookie, route string) *html.Node {
	t.Helper()
	rec := doWithCookie(srv, cookie, http.MethodGet, route)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s 状态码 %d", route, rec.Code)
	}
	return domTree(t, rec.Body.String())
}

// TestDOMHookRenderedShell 校验 layout shell 的钩子存在、由页面加载，且在 #page-view 之外。
func TestDOMHookRenderedShell(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "dom-shell@example.com", "password123")
	doc := domRender(t, srv, cookie, "/dashboard")

	for _, src := range domShellScripts {
		domRequireScript(t, doc, "/dashboard", src)
	}
	for _, want := range domShellIDs {
		domRequireOutside(t, doc, domSingle(t, doc, want.id, want.script, "/dashboard", want.why), want.script, "/dashboard", want.why)
	}
	if prompt := domSingle(t, doc, "reflection-prompt", "static/listening-reflections.js", "/dashboard", "听完后的轻提示"); !domHasAttr(prompt, "hidden") {
		t.Errorf("/dashboard 的 %s 初始应带 hidden\n  脚本：static/listening-reflections.js", domDescribe(prompt))
	}
	if shell := domSingle(t, doc, "listening-shell", "static/listening-session.js", "/dashboard", "常驻播放坞容器"); !domHasAttr(shell, "hidden") {
		t.Errorf("/dashboard 的 %s 初始应带 hidden；未开始播放时不应占位\n  脚本：static/listening-session.js", domDescribe(shell))
	}

	// 侧栏：脚本按 .nav-menu 后代取 .nav-menu-panel a，允许中间包装元素。
	nav := domSingle(t, doc, "site-nav", "static/nav-menu.js", "/dashboard", "主导航容器")
	if nav.Data != "nav" || !domHasClass(nav, "sidebar") {
		t.Errorf("/dashboard 的 %s 应为 nav.sidebar\n  脚本：static/nav-menu.js", domDescribe(nav))
	}
	menus := domFindAll(nav, func(node *html.Node) bool { return domHasClass(node, "nav-menu") })
	if len(menus) < 5 {
		t.Errorf("/dashboard 侧栏只有 %d 个 .nav-menu 分组，期望至少 5 个\n  脚本：static/nav-menu.js", len(menus))
	}
	for _, menu := range menus {
		if domFind(menu, func(node *html.Node) bool { return domHasClass(node, "nav-menu-panel") }) == nil {
			t.Errorf("/dashboard 的 %s 分组内没有 .nav-menu-panel；次级入口无法展开\n  脚本：static/nav-menu.js", domDescribe(menu))
			continue
		}
		if domFind(menu, func(node *html.Node) bool {
			return node.Data == "a" && domHasAncestor(node, menu) && domFind(menu, func(panel *html.Node) bool {
				return domHasClass(panel, "nav-menu-panel") && domHasAncestor(node, panel)
			}) != nil
		}) == nil {
			t.Errorf("/dashboard 的 %s 分组里没有 .nav-menu-panel 内的链接；当前分组无法标记\n  脚本：static/nav-menu.js", domDescribe(menu))
		}
	}
	for _, token := range []string{"nav-quick-link", "nav-primary", "nav-toggle"} {
		if domFind(doc, func(node *html.Node) bool { return domHasClass(node, token) }) == nil {
			t.Errorf("/dashboard 没有 .%s 元素\n  脚本：static/nav-menu.js", token)
		}
	}
	if domFind(doc, func(node *html.Node) bool { return domHasAttr(node, "data-nav-close") }) == nil {
		t.Errorf("/dashboard 没有 [data-nav-close] 遮罩\n  脚本：static/nav-menu.js")
	}

	// 播放坞控件、整理表单与录音表单都必须在各自常驻面板内。
	shell := domSingle(t, doc, "listening-shell", "static/listening-session.js", "/dashboard", "常驻播放坞容器")
	for _, id := range []string{"listening-title", "listening-position", "listening-seek", "listening-duration", "listening-toggle", "listening-back", "listening-forward", "listening-sleep", "listening-loop-start", "listening-loop-end", "listening-loop-set", "listening-loop-clear", "listening-vocal-boost", "listening-skip-silence", "listening-headphone-snip", "listening-prev", "listening-next", "listening-stop", "listening-snip", "listening-note", "listening-note-form", "listening-note-content", "listening-note-cancel", "listening-note-anchor", "listening-note-feedback", "listening-feedback"} {
		domRequireWithin(t, domSingle(t, doc, id, "static/listening-session.js", "/dashboard", "播放坞控件"), shell, "static/listening-session.js", "/dashboard", "播放坞作用域")
	}
	if got := domAttr(domSingle(t, doc, "listening-seek", "static/listening-session.js", "/dashboard", "播放位置"), "type"); got != "range" {
		t.Errorf("/dashboard 的 #listening-seek type=%q，期望 range\n  脚本：static/listening-session.js", got)
	}

	reflection := domSingle(t, doc, "reflection-editor", "static/listening-reflections.js", "/dashboard", "听后整理草稿面板")
	for _, id := range []string{"reflection-form", "reflection-anchor", "reflection-feedback", "reflection-remember", "reflection-uncertain", "reflection-apply", "reflection-question", "reflection-save", "reflection-sync", "reflection-hide", "reflection-cancel", "reflection-reload", "reflection-conflict", "reflection-conflict-text", "reflection-voice-start"} {
		domRequireWithin(t, domSingle(t, doc, id, "static/listening-reflections.js", "/dashboard", "听后整理表单"), reflection, "static/listening-reflections.js", "/dashboard", "整理草稿作用域")
	}
	for _, id := range []string{"reflection-start", "reflection-prompt-start", "reflection-prompt-dismiss"} {
		domRequireOutside(t, doc, domSingle(t, doc, id, "static/listening-reflections.js", "/dashboard", "整理入口"), "static/listening-reflections.js", "/dashboard", "整理入口在常驻面板内")
	}

	recorder := domSingle(t, doc, "voice-recorder", "static/voice-notes.js", "/dashboard", "语音笔记草稿面板")
	for _, id := range []string{"voice-anchor", "voice-status", "voice-stop-draft", "voice-stop-asr", "voice-transcribe", "voice-refresh", "voice-resume-play", "voice-hide", "voice-text", "voice-question", "voice-keep-audio", "voice-asr-result", "voice-asr-text", "voice-adopt", "voice-delete", "voice-save", "voice-reflection-field", "voice-reflection-adopt"} {
		domRequireWithin(t, domSingle(t, doc, id, "static/voice-notes.js", "/dashboard", "语音笔记草稿表单"), recorder, "static/voice-notes.js", "/dashboard", "录音草稿作用域")
	}
	domRequireOutside(t, doc, domSingle(t, doc, "voice-start", "static/voice-notes.js", "/dashboard", "录音入口"), "static/voice-notes.js", "/dashboard", "录音入口在常驻面板内")

	// 首页分支：整理提醒偏好表单，listening-reflections.js 读取其 class 与 dataset。
	pageView := domSingle(t, doc, "page-view", "static/app-navigation.js", "/dashboard", "客户端导航替换的内容区")
	prefs := domFind(doc, func(node *html.Node) bool { return domHasClass(node, "learning-home-form") })
	if prefs == nil {
		t.Errorf("/dashboard 没有 .learning-home-form；整理提醒偏好不会同步\n  脚本：static/listening-reflections.js")
	} else if !domHasAttr(prefs, "data-reflection-prompt") {
		t.Errorf("/dashboard 的 %s 缺少 data-reflection-prompt\n  脚本：static/listening-reflections.js", domDescribe(prefs))
	} else {
		// 表单必须随页面内容一起被替换：整理提醒偏好是页面级数据。
		domRequireWithin(t, prefs, pageView, "static/listening-reflections.js", "/dashboard", "首页整理提醒表单属于页面内容")
	}
}

// TestDOMHookRenderedSourceDetail 校验来源详情页的播放器容器与转录作用域。
func TestDOMHookRenderedSourceDetail(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "dom-source@example.com", "password123")
	published := "2026-01-02 03:04:05"
	sourceID := domSeedEpisode(t, srv, "dom-source", "钩子单集", "https://cdn.example.com/dom.mp3", &published)
	seedTranscript(t, srv, sourceID)

	route := "/sources/episode/" + sourceID
	doc := domRender(t, srv, cookie, route)
	for _, src := range domShellScripts {
		domRequireScript(t, doc, route, src)
	}
	domRequireScript(t, doc, route, "/static/player.js")

	pageView := domSingle(t, doc, "page-view", "static/player.js", route, "页面内容区")
	audio := domSingle(t, doc, "source-audio", "static/listening-session.js", route, "原音播放规格来源")
	domRequireWithin(t, audio, pageView, "static/listening-session.js", route, "原音元素属于页面内容")
	for _, attr := range []string{"data-source-type", "data-source-id", "data-audio-sha", "data-csrf", "data-snapshot", "data-version", "src"} {
		domRequireAttr(t, audio, attr, "static/listening-session.js", route, "specFrom 读取原音规格")
	}
	if got := domAttr(audio, "data-source-id"); got != sourceID {
		t.Errorf("%s 的 %s data-source-id=%q，期望 %q\n  脚本：static/listening-session.js", route, domDescribe(audio), got, sourceID)
	}

	// 转录作用域：每个 .seg 必须在 #page-view 内的 .transcript 内。
	transcript := domSingle(t, doc, "transcript", "static/listening-session.js", route, "转录容器")
	domRequireClass(t, transcript, "transcript", "static/listening-session.js", route, "specFrom 用 .transcript .seg 收集句子")
	domRequireWithin(t, transcript, pageView, "static/listening-session.js", route, "转录容器属于页面内容")
	segs := domFindAll(transcript, func(node *html.Node) bool { return domHasClass(node, "seg") })
	if len(segs) == 0 {
		t.Fatalf("%s 的转录容器里没有任何 .seg；播种的转录没有进入渲染结果", route)
	}
	for _, seg := range segs {
		for _, attr := range []string{"data-id", "data-start", "data-end"} {
			domRequireAttr(t, seg, attr, "static/listening-session.js", route, "整句跳转与 Snip")
		}
	}

	// data-utc：layout 内联脚本与 view-lifecycle.js 只改写已存在的属性。
	if domFind(doc, func(node *html.Node) bool { return domHasAttr(node, "data-utc") }) == nil {
		t.Errorf("%s 没有任何 [data-utc]；本地时间改写不会执行\n  脚本：static/view-lifecycle.js", route)
	}
}

// TestDOMHookRenderedSourceUnavailable 校验无原音时的 data-listening-unavailable 分支。
func TestDOMHookRenderedSourceUnavailable(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "dom-unavailable@example.com", "password123")
	sourceID := domSeedEpisode(t, srv, "dom-silent", "无原音单集", "", nil)

	route := "/sources/episode/" + sourceID
	doc := domRender(t, srv, cookie, route)
	pageView := domSingle(t, doc, "page-view", "static/player.js", route, "页面内容区")
	notice := domFind(doc, func(node *html.Node) bool { return domHasAttr(node, "data-listening-unavailable") })
	if notice == nil {
		t.Fatalf("%s 没有 [data-listening-unavailable]；不可播来源会被当成可播\n  脚本：static/player.js", route)
	}
	domRequireWithin(t, notice, pageView, "static/player.js", route, "不可播提示属于页面内容")
	if domAttr(notice, "data-source-type") != string(models.SourceEpisode) || domAttr(notice, "data-source-id") != sourceID {
		t.Errorf("%s 的 %s 没有指向当前来源（data-source-type=%q data-source-id=%q）\n  脚本：static/player.js", route, domDescribe(notice), domAttr(notice, "data-source-type"), domAttr(notice, "data-source-id"))
	}
	if domFind(doc, func(node *html.Node) bool { return domAttr(node, "id") == "source-audio" }) != nil {
		t.Errorf("%s 不可播时仍渲染了 #source-audio\n  脚本：static/listening-session.js", route)
	}
}

// TestDOMHookRenderedDJ 校验 DJ 页的清单容器与两类条目。
func TestDOMHookRenderedDJ(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "dom-dj@example.com", "password123")
	sourceID := domSeedEpisode(t, srv, "dom-dj", "DJ 单集", "https://cdn.example.com/dj.mp3", nil)
	seedHighlightAndNarration(t, srv, sourceID)

	route := "/sources/episode/" + sourceID + "/dj"
	doc := domRender(t, srv, cookie, route)
	for _, src := range append(domShellScripts, "/static/dj-player.js", "/static/dj-view.js") {
		domRequireScript(t, doc, route, src)
	}

	pageView := domSingle(t, doc, "page-view", "static/dj-view.js", route, "页面内容区")
	playlist := domSingle(t, doc, "playlist", "static/listening-session.js", route, "DJ 清单容器")
	domRequireWithin(t, playlist, pageView, "static/listening-session.js", route, "清单属于页面内容")
	for _, attr := range []string{"data-plan-id", "data-plan-version-bound", "data-audio-url", "data-audio-sha", "data-csrf", "data-snapshot", "data-snapshot-version", "data-note-segments", "data-source-type", "data-source-id"} {
		domRequireAttr(t, playlist, attr, "static/listening-session.js", route, "specFrom 读取 DJ 清单规格")
	}

	var evidence, narration int
	for _, item := range domFindAll(playlist, func(node *html.Node) bool { return domHasClass(node, "dj-item") }) {
		for _, attr := range []string{"data-position", "data-idx", "data-narration", "data-highlight-id", "data-segments"} {
			domRequireAttr(t, item, attr, "static/listening-session.js", route, "DJ 条目身份与句子索引")
		}
		if domAttr(item, "data-kind") == "narration" {
			narration++
			continue
		}
		evidence++
		for _, attr := range []string{"data-start", "data-end"} {
			domRequireAttr(t, item, attr, "static/listening-session.js", route, "原音条目起止时间")
		}
	}
	if evidence == 0 || narration == 0 {
		t.Errorf("%s 的 DJ 清单只有 %d 个原音条目、%d 个解说条目；两类条目都必须渲染\n  脚本：static/listening-session.js", route, evidence, narration)
	}
}

// TestDOMHookRenderedListeningQueue 校验队列容器与它自己的 data-csrf。
func TestDOMHookRenderedListeningQueue(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "dom-queue@example.com", "password123")
	sourceID := domSeedEpisode(t, srv, "dom-queue", "队列单集", "https://cdn.example.com/queue.mp3", nil)
	if _, err := srv.store.ChangeListeningQueue(t.Context(), 0, store.ListeningQueueChange{Action: "add", SourceType: models.SourceEpisode, SourceID: sourceID, Mode: "original"}); err != nil {
		t.Fatalf("加入队列失败: %v", err)
	}

	route := "/listening-queue"
	doc := domRender(t, srv, cookie, route)
	for _, src := range append(domShellScripts, "/static/listening-queue.js") {
		domRequireScript(t, doc, route, src)
	}

	pageView := domSingle(t, doc, "page-view", "static/app-navigation.js", route, "页面内容区")
	queue := domSingle(t, doc, "listening-queue", "static/listening-session.js", route, "队列容器")
	domRequireWithin(t, queue, pageView, "static/listening-queue.js", route, "队列属于页面内容")
	// 播放坞改队列时读的是该元素自身的 dataset.csrf。
	domRequireAttr(t, queue, "data-csrf", "static/listening-session.js", route, "播放坞从 #listening-queue 的 dataset.csrf 取回退令牌")
	for _, id := range []string{"queue-items", "queue-feedback", "queue-autoplay"} {
		domRequireWithin(t, domSingle(t, doc, id, "static/listening-queue.js", route, "队列交互元素"), queue, "static/listening-queue.js", route, "队列交互元素作用域")
	}
	if domFind(doc, func(node *html.Node) bool { return domHasAttr(node, "data-queue-action") }) == nil {
		t.Errorf("%s 没有 [data-queue-action] 按钮\n  脚本：static/listening-queue.js", route)
	}
	if domFind(doc, func(node *html.Node) bool { return domHasAttr(node, "data-queue-id") }) == nil {
		t.Errorf("%s 没有 [data-queue-id] 条目；播种的队列没有进入渲染结果\n  脚本：static/listening-queue.js", route)
	}
}

// TestDOMHookRenderedReflectionDraftBranch 校验整理记录页的草稿分支。
func TestDOMHookRenderedReflectionDraftBranch(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "dom-reflection@example.com", "password123")
	sourceID := domSeedEpisode(t, srv, "dom-reflection", "整理单集", "https://cdn.example.com/reflection.mp3", nil)
	seedTranscript(t, srv, sourceID)
	snapshot, err := srv.store.FreezeSourceSnapshot(t.Context(), models.SourceEpisode, sourceID)
	if err != nil {
		t.Fatalf("冻结快照失败: %v", err)
	}
	capture := store.ListeningCapture{
		SourceType: string(models.SourceEpisode),
		SourceID:   sourceID,
		Title:      "整理单集",
		Anchor:     models.NoteAnchor{SnapshotID: snapshot.ID, Version: snapshot.ContentVersion, Position: 3, Mode: "original", SegmentIDs: []string{"seg-0001"}},
	}
	reflection, err := srv.store.StartListeningReflection(t.Context(), uuid.NewString(), capture, "", 0)
	if err != nil {
		t.Fatalf("创建整理草稿失败: %v", err)
	}

	route := "/listening-reflections"
	doc := domRender(t, srv, cookie, route)
	for _, src := range domShellScripts {
		domRequireScript(t, doc, route, src)
	}
	pageView := domSingle(t, doc, "page-view", "static/listening-reflections.js", route, "页面内容区")
	// 限定在 #page-view 内：layout 的常驻播放坞也有一个同名属性，全局查找会被它满足。
	if domFind(pageView, func(node *html.Node) bool { return domHasAttr(node, "data-reflection-start") }) == nil {
		t.Errorf("%s 的 #page-view 内没有 [data-reflection-start]；整理记录页入口丢失\n  脚本：static/listening-reflections.js", route)
	}
	// 草稿分支：只有 state=draft 才渲染 [data-reflection-open]。
	open := domFind(pageView, func(node *html.Node) bool { return domHasAttr(node, "data-reflection-open") })
	if open == nil {
		t.Fatalf("%s 的 #page-view 内没有 [data-reflection-open]；草稿分支没有渲染\n  脚本：static/listening-reflections.js", route)
	}
	if got := domAttr(open, "data-reflection-open"); got != reflection.ID {
		t.Errorf("%s 的 %s data-reflection-open=%q，期望草稿 id %q\n  脚本：static/listening-reflections.js", route, domDescribe(open), got, reflection.ID)
	}
	domRequireWithin(t, open, pageView, "static/listening-reflections.js", route, "点击委托收在 #page-view 上")
	// 侧栏属于常驻布局：客户端导航不能替换它，否则分组标记与抽屉状态丢失。
	domRequireOutside(t, doc, domSingle(t, doc, "site-nav", "static/nav-menu.js", route, "主导航容器"), "static/nav-menu.js", route, "侧栏在常驻区域")
}

// TestDOMHookRenderedVoiceNotes 校验语音页的委托根、入口与真实服务器草稿。
func TestDOMHookRenderedVoiceNotes(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "dom-voice@example.com", "password123")
	sourceID := domSeedEpisode(t, srv, "dom-voice", "语音单集", "https://cdn.example.com/voice.mp3", nil)
	seedTranscript(t, srv, sourceID)
	snapshot, err := srv.store.FreezeSourceSnapshot(t.Context(), models.SourceEpisode, sourceID)
	if err != nil {
		t.Fatalf("冻结快照失败: %v", err)
	}
	anchor, err := json.Marshal(models.NoteAnchor{SnapshotID: snapshot.ID, Version: snapshot.ContentVersion, Position: 2, Mode: "original", SegmentIDs: []string{"seg-0001"}})
	if err != nil {
		t.Fatalf("序列化锚点失败: %v", err)
	}
	draft, _, err := srv.store.CreateVoiceNoteDraft(t.Context(), store.VoiceNoteDraft{
		ID: uuid.NewString(), SourceType: models.SourceEpisode, SourceID: sourceID,
		AnchorJSON: string(anchor), UploadSHA256: strings.Repeat("a", 64), AudioSHA256: strings.Repeat("b", 64),
		AudioFile: uuid.NewString() + ".wav", DurationSeconds: 3, SizeBytes: 96044, Text: "我的原始理解",
	})
	if err != nil {
		t.Fatalf("创建语音草稿失败: %v", err)
	}

	route := "/voice-notes"
	doc := domRender(t, srv, cookie, route)
	for _, src := range domShellScripts {
		domRequireScript(t, doc, route, src)
	}
	pageView := domSingle(t, doc, "page-view", "static/voice-notes.js", route, "页面内容区")
	view := domSingle(t, doc, "voice-notes-view", "static/voice-notes.js", route, "点击委托根")
	domRequireWithin(t, view, pageView, "static/voice-notes.js", route, "委托根属于页面内容")
	domRequireWithin(t, domSingle(t, doc, "voice-local-list", "static/voice-notes.js", route, "本地草稿列表容器"), view, "static/voice-notes.js", route, "草稿列表在委托根内")
	for _, value := range []string{"start", "local"} {
		button := domFind(view, func(node *html.Node) bool { return domAttr(node, "data-voice-action") == value })
		if button == nil {
			t.Errorf("%s 的 %s 内没有 [data-voice-action=%q] 按钮\n  脚本：static/voice-notes.js", route, domDescribe(view), value)
		}
	}
	// 服务器草稿分支：openServer 读取 [data-voice-open]，必须来自真实草稿。
	open := domFind(view, func(node *html.Node) bool { return domHasAttr(node, "data-voice-open") })
	if open == nil {
		t.Fatalf("%s 没有 [data-voice-open]；服务器草稿无法从页面打开\n  脚本：static/voice-notes.js", route)
	}
	if got := domAttr(open, "data-voice-open"); got != draft.ID {
		t.Errorf("%s 的 %s data-voice-open=%q，期望草稿 id %q\n  脚本：static/voice-notes.js", route, domDescribe(open), got, draft.ID)
	}
	// 录音面板属于 layout，每页都在 #page-view 之外，入口按钮必须能启动它。
	domRequireOutside(t, doc, domSingle(t, doc, "voice-recorder", "static/voice-notes.js", route, "录音面板容器"), "static/voice-notes.js", route, "录音面板在常驻区域")
	domRequireOutside(t, doc, domSingle(t, doc, "voice-start", "static/voice-notes.js", route, "录音入口"), "static/voice-notes.js", route, "录音入口在常驻区域")
}

// TestDOMHookRenderedParserSelfCheck 用小型静态 HTML 证明解析树与作用域判定
// 按浏览器规则工作：void 元素不吞后续元素、中间包装层不影响后代匹配、
// 同一行相邻元素不互相补齐属性。
func TestDOMHookRenderedParserSelfCheck(t *testing.T) {
	body := `<!DOCTYPE html><html><body>
	<nav id="site-nav" class="sidebar">
	  <details class="nav-menu"><summary>资料库</summary><div class="nav-menu-wrap"><div class="nav-menu-panel"><a href="/podcasts">播客</a></div></div></details>
	</nav>
	<div id="page-view"><input id="inside-input"><div id="after-input">后续内容</div></div>
	<div id="listening-queue" data-revision="1"><span data-csrf="moved"></span></div>
	<div id="a" data-start="1"></div><div id="b" data-end="2"></div>
	</body></html>`
	doc := domTree(t, body)

	// void 元素（input）不能吞掉后续兄弟元素。
	afterInput := domSingle(t, doc, "after-input", "自检", "静态样例", "input 之后的元素")
	if afterInput.Parent == nil || domAttr(afterInput.Parent, "id") != "page-view" {
		t.Errorf("自检失败：void 元素 input 吞掉了后续元素，%s 的父节点不是 #page-view", domDescribe(afterInput))
	}

	// 中间包装层不影响 .nav-menu-panel a 的后代匹配。
	nav := domSingle(t, doc, "site-nav", "自检", "静态样例", "侧栏")
	menu := domFind(nav, func(node *html.Node) bool { return domHasClass(node, "nav-menu") })
	if menu == nil {
		t.Fatalf("自检失败：样例缺少 .nav-menu 分组")
	}
	panel := domFind(menu, func(node *html.Node) bool { return domHasClass(node, "nav-menu-panel") })
	if panel == nil {
		t.Fatalf("自检失败：中间包装层导致 .nav-menu-panel 匹配失败")
	}
	if domFind(panel, func(node *html.Node) bool { return node.Data == "a" }) == nil {
		t.Errorf("自检失败：.nav-menu-panel 内的链接没有被找到")
	}

	// 相邻元素不互相补齐属性。
	a := domSingle(t, doc, "a", "自检", "静态样例", "相邻元素")
	if domHasAttr(a, "data-end") {
		t.Errorf("自检失败：相邻元素的 data-end 被当成 #a 的属性")
	}

	// data-csrf 在兄弟元素上时，不能算作队列容器的属性。
	queue := domSingle(t, doc, "listening-queue", "自检", "静态样例", "队列容器")
	if domHasAttr(queue, "data-csrf") {
		t.Errorf("自检失败：兄弟元素的 data-csrf 被当成 #listening-queue 的属性")
	}
}
