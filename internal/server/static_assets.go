package server

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
)

// staticETags 按内容为嵌入的静态资源计算 ETag（二进制内不变）。静态 URL 不带内容哈希，
// 所以配 Cache-Control: no-cache：浏览器每次带 If-None-Match 复核，未变更只收 304，
// 升级后也不会沿用旧脚本。
var staticETags = sync.OnceValue(func() map[string]string {
	root, err := StaticFS()
	if err != nil {
		panic(err)
	}
	etags := map[string]string{}
	err = fs.WalkDir(root, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		body, err := fs.ReadFile(root, name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(body)
		etags["/"+name] = `"` + hex.EncodeToString(sum[:10]) + `"`
		return nil
	})
	if err != nil {
		panic(err)
	}
	return etags
})

// staticAssets 在文件服务外包一层内容 ETag 与条件请求；r.URL.Path 已去掉 /static/ 前缀。
func staticAssets(files http.FileSystem) http.Handler {
	fileServer := http.FileServer(files)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if etag := staticETags()[path.Clean("/"+r.URL.Path)]; etag != "" {
			w.Header().Set("ETag", etag)
			w.Header().Set("Cache-Control", "no-cache")
			if etagMatches(r.Header.Get("If-None-Match"), etag) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		fileServer.ServeHTTP(w, r)
	})
}

// etagMatches 按弱比较判断 If-None-Match 是否命中：gzip 会把强 ETag 降为 W/ 形式，两者是同一资源。
func etagMatches(header, etag string) bool {
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || strings.TrimPrefix(candidate, "W/") == strings.TrimPrefix(etag, "W/") {
			return true
		}
	}
	return false
}
