package server

import (
	"compress/gzip"
	"mime"
	"net/http"
	"strings"
	"sync"
)

// compressibleTypes 是按文本压缩的响应类型；音频、图片等媒体与按字节范围传输的响应保持原样。
var compressibleTypes = map[string]bool{
	"text/html": true, "text/css": true, "text/plain": true, "image/svg+xml": true,
	"application/javascript": true, "text/javascript": true,
	"application/json": true, "application/manifest+json": true,
}

var gzipWriterPool = sync.Pool{New: func() any { return new(gzip.Writer) }}

// gzipResponses 对声明支持 gzip 的客户端压缩文本类响应。处理器要到首次写正文才给出
// Content-Type，所以是否压缩推迟到那时决定；此前 WriteHeader 收到的 2xx 状态码先暂存，
// 处理器结束时仍未写正文的再补发。带 Range 的请求直接交给原处理器，不破坏分段传输。
func gzipResponses(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") || r.Header.Get("Range") != "" {
			next.ServeHTTP(w, r)
			return
		}
		g := &gzipResponseWriter{ResponseWriter: w}
		next.ServeHTTP(g, r)
		g.finish()
	})
}

// gzipResponseWriter 包装 ResponseWriter：记录尚未转发给底层的状态码，并在首次写入时
// 决定压缩还是原样透传。
type gzipResponseWriter struct {
	http.ResponseWriter
	status    int // 已收到但尚未转发给底层的状态码；0 表示处理器还没调用 WriteHeader
	forwarded bool
	plain     bool // 已透传：状态码与头部原样发出，正文不压缩
	zw        *gzip.Writer
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.status != 0 {
		return
	}
	g.status = code
	// 只有可能带正文的 2xx 才考虑压缩；其余状态码立即连同头部原样发出。
	if code < 200 || code >= 300 || code == http.StatusNoContent || code == http.StatusPartialContent || g.Header().Get("Content-Encoding") != "" || g.Header().Get("Content-Range") != "" {
		g.passthrough()
	}
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if g.status == 0 {
		g.WriteHeader(http.StatusOK)
	}
	if g.plain {
		return g.ResponseWriter.Write(p)
	}
	if g.zw == nil {
		mediaType, _, _ := mime.ParseMediaType(g.Header().Get("Content-Type"))
		if !compressibleTypes[mediaType] {
			g.passthrough()
			return g.ResponseWriter.Write(p)
		}
		g.start()
	}
	return g.zw.Write(p)
}

// passthrough 原样转发暂存的状态码；此后正文不再压缩。
func (g *gzipResponseWriter) passthrough() {
	g.plain = true
	if !g.forwarded {
		g.ResponseWriter.WriteHeader(g.status)
		g.forwarded = true
	}
}

// start 开始压缩：Content-Length 不再准确故移除；强 ETag 降为弱（同一资源的两种编码
// 不共享强 ETag）；并声明响应随 Accept-Encoding 变化。
func (g *gzipResponseWriter) start() {
	h := g.Header()
	h.Del("Content-Length")
	if etag := h.Get("ETag"); strings.HasPrefix(etag, `"`) {
		h.Set("ETag", "W/"+etag)
	}
	h.Add("Vary", "Accept-Encoding")
	h.Set("Content-Encoding", "gzip")
	g.ResponseWriter.WriteHeader(g.status)
	g.forwarded = true
	g.zw = gzipWriterPool.Get().(*gzip.Writer)
	g.zw.Reset(g.ResponseWriter)
}

// finish 在处理器返回后收尾：写出 gzip 尾部并归还 writer；处理器始终没写正文时补发暂存的状态码。
func (g *gzipResponseWriter) finish() {
	if g.zw != nil {
		_ = g.zw.Close()
		gzipWriterPool.Put(g.zw)
	} else if g.status != 0 && !g.forwarded {
		g.ResponseWriter.WriteHeader(g.status)
	}
}

// Unwrap 让 http.ResponseController 能操作底层 writer（刷新、Hijack 等）。
func (g *gzipResponseWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }
