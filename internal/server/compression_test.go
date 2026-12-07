package server

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// decodeBody 读取响应正文；带 gzip 编码时先解压。
func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	body := rec.Body.Bytes()
	if rec.Header().Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(rec.Body)
		if err != nil {
			t.Fatalf("新建 gzip reader: %v", err)
		}
		body, err = io.ReadAll(zr)
		if err != nil {
			t.Fatalf("解压正文: %v", err)
		}
	}
	return string(body)
}

// TestGzipResponsesCompressTextOnly 覆盖压缩决策：文本类 2xx 压缩并保留状态码；
// 媒体类型、Range、非 2xx 与未声明 gzip 的客户端原样透传。
func TestGzipResponsesCompressTextOnly(t *testing.T) {
	body := strings.Repeat("<p>OrangeCast 转录</p>", 100)
	h := gzipResponses(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		switch r.URL.Path {
		case "/html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write([]byte(body))
		case "/created":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/accepted":
			w.WriteHeader(http.StatusAccepted)
		case "/audio":
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write([]byte(body))
		case "/missing":
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	cases := []struct {
		target, acceptEncoding, rangeHeader string
		wantStatus                          int
		wantGzip                            bool
		wantBody                            string
	}{
		{"/html", "gzip", "", 200, true, body},
		{"/html", "", "", 200, false, body},
		{"/created", "gzip", "", 201, true, `{"ok":true}`},
		{"/accepted", "gzip", "", 202, false, ""},
		{"/audio", "gzip", "", 200, false, body},
		{"/missing", "gzip", "", 404, false, "not found\n"},
		{"/html", "gzip", "bytes=0-9", 200, false, body},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, c.target, nil)
		if c.acceptEncoding != "" {
			req.Header.Set("Accept-Encoding", c.acceptEncoding)
		}
		if c.rangeHeader != "" {
			req.Header.Set("Range", c.rangeHeader)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.wantStatus {
			t.Errorf("%s 状态码 %d，期望 %d", c.target, rec.Code, c.wantStatus)
		}
		if got := rec.Header().Get("Content-Encoding") == "gzip"; got != c.wantGzip {
			t.Errorf("%s Content-Encoding=%q，期望压缩=%v", c.target, rec.Header().Get("Content-Encoding"), c.wantGzip)
		}
		if got := decodeBody(t, rec); got != c.wantBody {
			t.Errorf("%s 正文不一致（长度 %d，期望 %d）", c.target, len(got), len(c.wantBody))
		}
		if c.wantGzip && (rec.Header().Get("Content-Length") != "" || !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") || rec.Header().Get("ETag") != `W/"v1"`) {
			t.Errorf("%s 压缩响应头不正确：Content-Length=%q Vary=%q ETag=%q", c.target, rec.Header().Get("Content-Length"), rec.Header().Get("Vary"), rec.Header().Get("ETag"))
		}
	}
}

// TestStaticAssetsServeContentETag 固化静态资源的条件请求：首访带内容 ETag 与 no-cache，
// 携带命中值时返回空 304；经 gzip 压缩后降级的弱 ETag 同样命中。整机路由在最外层压缩。
func TestStaticAssetsServeContentETag(t *testing.T) {
	files, err := StaticFS()
	if err != nil {
		t.Fatal(err)
	}
	h := gzipResponses(http.StripPrefix("/static/", staticAssets(http.FS(files))))
	get := func(acceptEncoding, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/static/app.css", nil)
		if acceptEncoding != "" {
			req.Header.Set("Accept-Encoding", acceptEncoding)
		}
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	css, err := staticFS.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	first := get("", "")
	etag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || etag == "" || first.Header().Get("Cache-Control") != "no-cache" || decodeBody(t, first) != string(css) {
		t.Fatalf("首访响应不正确：status=%d etag=%q cache=%q", first.Code, etag, first.Header().Get("Cache-Control"))
	}
	if cached := get("", etag); cached.Code != http.StatusNotModified || cached.Body.Len() != 0 {
		t.Errorf("If-None-Match 命中应返回空 304，得到 %d/%d 字节", cached.Code, cached.Body.Len())
	}
	if stale := get("", `"00000000000000000000"`); stale.Code != http.StatusOK || decodeBody(t, stale) != string(css) {
		t.Errorf("ETag 不匹配应返回完整正文，得到 %d", stale.Code)
	}
	compressed := get("gzip", "")
	if body := decodeBody(t, compressed); compressed.Header().Get("Content-Encoding") != "gzip" || body != string(css) || compressed.Header().Get("ETag") != "W/"+etag {
		t.Errorf("gzip 首访应压缩、ETag 降为弱值且正文一致：encoding=%q etag=%q", compressed.Header().Get("Content-Encoding"), compressed.Header().Get("ETag"))
	}
	// 浏览器缓存的是 gzip 变体（弱 ETag），复核时同样命中。
	if cached := get("gzip", "W/"+etag); cached.Code != http.StatusNotModified {
		t.Errorf("弱 ETag 复核应 304，得到 %d", cached.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/static/icon-192.png", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("ETag") == "" {
		t.Errorf("PNG 不应压缩且应带 ETag：status=%d encoding=%q etag=%q", rec.Code, rec.Header().Get("Content-Encoding"), rec.Header().Get("ETag"))
	}

	// 整机路由：gzip 中间件在最外层，经 Router() 的静态请求同样被压缩。
	srv := newTestServer(t)
	req = httptest.NewRequest(http.MethodGet, "/static/app.css", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec = httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" || decodeBody(t, rec) != string(css) {
		t.Errorf("Router 应压缩静态资源：status=%d encoding=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
}
