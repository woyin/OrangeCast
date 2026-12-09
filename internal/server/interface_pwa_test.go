package server

import (
	"bytes"
	"encoding/json"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// pngDimensions 解码 PNG 并返回宽高；失败即终止测试。
func pngDimensions(t *testing.T, raw []byte) (int, int) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("不是可解码的 PNG: %v", err)
	}
	b := img.Bounds()
	return b.Dx(), b.Dy()
}

// parseIconSize 解析 manifest 的 "192x192" 尺寸声明。
func parseIconSize(raw string) (int, int, bool) {
	parts := strings.SplitN(raw, "x", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	w, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, false
	}
	h, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, false
	}
	return w, h, true
}

// TestPWAIconsExistAndMatchManifest 校验 manifest 声明的 PNG 图标真实存在且尺寸一致，
// 并校验常驻布局声明了真实的 apple-touch-icon（180x180）。只读取公开静态资源。
func TestPWAIconsExistAndMatchManifest(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "pwa-icons@example.com", "password123")

	rec := doWithCookie(srv, cookie, http.MethodGet, "/manifest.webmanifest")
	if rec.Code != http.StatusOK {
		t.Fatalf("manifest 状态码 %d", rec.Code)
	}
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &manifest); err != nil {
		t.Fatalf("manifest 不是合法 JSON: %v", err)
	}
	var icons []map[string]string
	if err := json.Unmarshal(manifest["icons"], &icons); err != nil {
		t.Fatalf("manifest icons 不可解析: %v", err)
	}
	if len(icons) == 0 {
		t.Fatal("manifest 未声明任何图标")
	}
	checkedPNG := 0
	for _, icon := range icons {
		if icon["type"] != "image/png" {
			continue
		}
		checkedPNG++
		wantW, wantH, ok := parseIconSize(icon["sizes"])
		if !ok {
			t.Fatalf("图标 %s 尺寸声明不可解析: %q", icon["src"], icon["sizes"])
		}
		fileRec := doWithCookie(srv, cookie, http.MethodGet, icon["src"])
		if fileRec.Code != http.StatusOK {
			t.Fatalf("GET %s 期望 200，实际 %d", icon["src"], fileRec.Code)
		}
		gotW, gotH := pngDimensions(t, fileRec.Body.Bytes())
		if gotW != wantW || gotH != wantH {
			t.Fatalf("%s 实际尺寸 %dx%d，与 manifest 声明 %s 不一致", icon["src"], gotW, gotH, icon["sizes"])
		}
	}
	if checkedPNG == 0 {
		t.Fatal("manifest 没有可安装所需的 PNG 图标")
	}

	page := doWithCookie(srv, cookie, http.MethodGet, "/dashboard")
	if page.Code != http.StatusOK {
		t.Fatalf("dashboard 状态码 %d", page.Code)
	}
	body := page.Body.String()
	if !strings.Contains(body, "rel=\"apple-touch-icon\"") || !strings.Contains(body, "sizes=\"180x180\"") {
		t.Error("布局缺少 apple-touch-icon 声明")
	}
	if !strings.Contains(body, "/static/icon-192.png") {
		t.Error("布局缺少 192 PNG 图标声明")
	}
	touch := doWithCookie(srv, cookie, http.MethodGet, "/static/apple-touch-icon.png")
	if touch.Code != http.StatusOK {
		t.Fatalf("apple-touch-icon 状态码 %d", touch.Code)
	}
	if w, h := pngDimensions(t, touch.Body.Bytes()); w != 180 || h != 180 {
		t.Fatalf("apple-touch-icon 尺寸 %dx%d，期望 180x180", w, h)
	}
}

// TestNavigationGroupsAndQuickEntries 校验主导航保持约六组，常用入口直接可见，
// 且 Snip 与笔记组织入口相连；导航全部指向站内路径。
func TestNavigationGroupsAndQuickEntries(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "nav-structure@example.com", "password123")
	rec := doWithCookie(srv, cookie, http.MethodGet, "/dashboard")
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard 状态码 %d", rec.Code)
	}
	body := rec.Body.String()

	groups := strings.Count(body, "class=\"nav-menu\"")
	if groups < 4 || groups > 6 {
		t.Errorf("主导航分组应为 4-6 组（情景分组+系统治理），实际 %d", groups)
	}
	quickSnip := "class=\"nav-quick-link\" href=\"/snips\""
	quickNotes := "class=\"nav-quick-link\" href=\"/notes\""
	for _, quick := range []string{quickSnip, quickNotes, "class=\"nav-quick-link\" href=\"/review/daily\"", "class=\"nav-quick-link\" href=\"/search\""} {
		if !strings.Contains(body, quick) {
			t.Errorf("常用入口缺少 %q", quick)
		}
	}
	if strings.Index(body, quickSnip) > strings.Index(body, quickNotes) {
		t.Error("常用入口中 Snip 应排在笔记组织入口之前，保持两者相邻")
	}
	digestGroup := strings.Index(body, "<summary>今日消化</summary>")
	if digestGroup < 0 {
		t.Fatal("缺少今日消化分组")
	}
	groupEnd := strings.Index(body[digestGroup:], "</details>")
	if groupEnd < 0 {
		t.Fatal("今日消化分组未闭合")
	}
	if !strings.Contains(body[digestGroup:digestGroup+groupEnd], "href=\"/snips\"") {
		t.Error("今日消化分组应包含 Snip 入口")
	}

	for _, pattern := range []string{"src=\"http://", "src=\"https://", "href=\"http://", "href=\"https://"} {
		if strings.Contains(body, pattern) {
			t.Errorf("布局出现外部资源依赖 %q", pattern)
		}
	}
	for _, href := range []string{"/snips", "/notes", "/keypoints", "/graph", "/review/daily", "/search", "/podcasts", "/offline"} {
		link := doWithCookie(srv, cookie, http.MethodGet, href)
		if link.Code != http.StatusOK && link.Code != http.StatusSeeOther {
			t.Errorf("导航入口 %s 返回 %d", href, link.Code)
		}
	}
}

// TestInterfaceAssetsAreLocalAndKeyboardReady 校验图谱与导图脚本本地提供，
// 且包含键盘激活与有界计算的关键实现。
func TestInterfaceAssetsAreLocalAndKeyboardReady(t *testing.T) {
	staticFS, err := StaticFS()
	if err != nil {
		t.Fatal(err)
	}
	graphJS, err := fs.ReadFile(staticFS, "force-graph.js")
	if err != nil {
		t.Fatalf("读取 force-graph.js: %v", err)
	}
	graphSrc := string(graphJS)
	for _, want := range []string{"tabindex", "keydown", "MAX_NODES", "MAX_LINKS", "document.hidden", "/documents/"} {
		if !strings.Contains(graphSrc, want) {
			t.Errorf("force-graph.js 缺少 %q", want)
		}
	}
	if strings.Contains(graphSrc, "https://cdn") || strings.Contains(graphSrc, "d3.min.js") {
		t.Error("force-graph.js 不应引用外部 CDN")
	}

	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "interface-assets@example.com", "password123")
	graph := doWithCookie(srv, cookie, http.MethodGet, "/graph")
	if graph.Code != http.StatusOK {
		t.Fatalf("graph 状态码 %d", graph.Code)
	}
	graphBody := graph.Body.String()
	if strings.Contains(graphBody, "https://") || strings.Contains(graphBody, "http://") {
		t.Error("图谱页面不应依赖外部主机")
	}
	if !strings.Contains(graphBody, "id=\"graph-feedback\"") {
		t.Error("图谱页面缺少加载状态提示区")
	}
	if strings.Contains(graphBody, "支持离线渲染") {
		t.Error("图谱页面不应声称离线可取动态数据")
	}

	sourceID := seedPracticeSource(t, srv, "interface-mm")
	card := "{\"title\":\"卡\",\"summary\":{\"text\":\"s\",\"citations\":[\"seg-0001\"]},\"keyPoints\":[],\"chapters\":[],\"quotes\":[],\"tags\":[],\"suggestedQuestions\":[]}"
	if err := seedCardVersion(t, srv, sourceID, card); err != nil {
		t.Fatal(err)
	}
	page := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/"+sourceID+"/mindmap")
	if page.Code != http.StatusOK {
		t.Fatalf("mindmap 状态码 %d", page.Code)
	}
	mindBody := page.Body.String()
	for _, want := range []string{
		"id=\"mindmap-expand\"", "id=\"mindmap-collapse\"", "aria-live=\"polite\"",
		"data-source-type=\"episode\"", "keydown", "aria-expanded", "sessionStorage",
		"document.referrer", "/documents/", "id=\"mindmap-back\"",
	} {
		if !strings.Contains(mindBody, want) {
			t.Errorf("导图页面缺少 %q", want)
		}
	}
	if !strings.Contains(mindBody, "/api/mindmap/episode/"+sourceID) {
		t.Error("导图页面应引用只读数据地址")
	}
}

// TestPWAIconFilesAreServedAsPNG 校验静态目录实际包含 manifest 引用的三个 PNG。
func TestPWAIconFilesAreServedAsPNG(t *testing.T) {
	srv := newTestServer(t)
	for _, name := range []string{"icon-192.png", "icon-512.png", "apple-touch-icon.png"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/static/"+name, nil)
		srv.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s 状态码 %d", name, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/png") {
			t.Errorf("%s Content-Type=%q", name, ct)
		}
		if _, err := io.ReadAll(rec.Body); err != nil {
			t.Fatalf("%s 读取失败: %v", name, err)
		}
	}
}
