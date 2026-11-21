package server

import "net/http"

// handleWebManifest 输出 PWA 的 Web App Manifest。
//
// manifest 是公开只读资源：它只声明静态元数据与图标，不包含任何用户数据，
// 也不触发私密缓存或离线授权。图标由静态资源目录提供，installability 的
// 判定由浏览器在 HTTPS 或 localhost 下完成。
func (srv *Server) handleWebManifest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write([]byte(webManifestJSON))
}

const webManifestJSON = `{
  "name": "OrangeCast · 播客听学与知识工作空间",
  "short_name": "OrangeCast",
  "start_url": "/dashboard",
  "scope": "/",
  "display": "standalone",
  "background_color": "#f8fafc",
  "theme_color": "#4f46e5",
  "icons": [
    {
      "src": "/static/icon.svg",
      "sizes": "any",
      "type": "image/svg+xml",
      "purpose": "any maskable"
    },
    {
      "src": "/static/icon-192.png",
      "sizes": "192x192",
      "type": "image/png",
      "purpose": "any maskable"
    },
    {
      "src": "/static/icon-512.png",
      "sizes": "512x512",
      "type": "image/png",
      "purpose": "any maskable"
    }
  ]
}
`
