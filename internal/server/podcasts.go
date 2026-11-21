// Package server 实现 OrangeCast 的 HTTP 层：路由、handler、模板渲染与 REST API。
// 按职责拆分到多个文件（本文件：Podcast 订阅与 Upload 管理）。
package server

import (
	"net/http"
	"os"
	"strings"

	"github.com/woyin/orangecast/internal/auth"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/safehttp"
)

func (srv *Server) handlePodcasts(w http.ResponseWriter, r *http.Request) {
	ps, err := srv.store.ListPodcasts(r.Context())
	if err != nil {
		http.Error(w, "加载失败", http.StatusInternalServerError)
		return
	}
	srv.tmpl.Render(w, "podcasts.html", map[string]any{"Podcasts": ps})
}
func (srv *Server) handlePodcastNew(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		srv.tmpl.Render(w, "podcast_new.html", map[string]any{"CSRF": auth.CSRFValue(r)})
		return
	}
	feedURL := strings.TrimSpace(r.FormValue("feed_url"))
	podcast, eps, err := srv.fetchFeed(feedURL)
	if err != nil {
		srv.tmpl.Render(w, "podcast_new.html", map[string]any{"Error": "抓取/解析 feed 失败: " + err.Error(), "CSRF": auth.CSRFValue(r)})
		return
	}
	p, err := srv.store.CreatePodcast(r.Context(), feedURL, podcast.Title, podcast.Description, podcast.ImageURL)
	if err != nil {
		srv.tmpl.Render(w, "podcast_new.html", map[string]any{"Error": "订阅失败（可能已订阅）", "CSRF": auth.CSRFValue(r)})
		return
	}
	if _, err := srv.store.MergeEpisodes(r.Context(), p.ID, eps); err != nil {
		http.Error(w, "保存单集失败", http.StatusInternalServerError)
		return
	}
	_ = srv.store.UpdatePodcastFetched(r.Context(), p.ID)
	http.Redirect(w, r, "/podcasts/"+p.ID, http.StatusSeeOther)
}

// episodePreview 是播客详情页里单集的元数据预览。
// 简介只保留纯文本（模板自动转义），章节与原始音频地址原样给出，便于订阅前判断内容。
type episodePreview struct {
	Episode          *models.Episode
	ShownotesPreview string
	Chapters         []models.ShownotesChapter
}

func (srv *Server) handlePodcastDetail(w http.ResponseWriter, r *http.Request) {
	// /podcasts/{id} 或 /podcasts/new
	path := strings.TrimPrefix(r.URL.Path, "/podcasts/")
	if path == "new" {
		srv.handlePodcastNew(w, r)
		return
	}
	p, err := srv.store.GetPodcastByID(r.Context(), path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	page := pageParam(r)
	const perPage = 10
	eps, total, err := srv.store.ListEpisodesPaginated(r.Context(), path, page, perPage)
	if err != nil {
		http.Error(w, "加载单集失败", http.StatusInternalServerError)
		return
	}
	previews := make([]episodePreview, 0, len(eps))
	for _, ep := range eps {
		previews = append(previews, episodePreview{
			Episode:          ep,
			ShownotesPreview: truncateRunes(cleanShownotesText(ep.Description), 600),
			Chapters:         ep.Chapters,
		})
	}
	batchEnqueued := r.URL.Query().Get("enqueued")
	batchSkipped := r.URL.Query().Get("skipped")
	batchDone := ""
	if batchEnqueued != "" || batchSkipped != "" {
		batchDone = "1"
	}
	srv.tmpl.Render(w, "podcast_detail.html", map[string]any{
		"Podcast": p, "Episodes": eps, "EpisodePreviews": previews, "CSRF": auth.CSRFValue(r),
		"BatchDone": batchDone, "BatchEnqueued": batchEnqueued, "BatchSkipped": batchSkipped,
		"Page": page, "TotalPages": totalPages(total, perPage), "Total": total,
		"PrevPage": page - 1, "NextPage": page + 1,
	})
}

// handlePodcastIngestionPolicy updates the Owner-selected automatic ingestion policy.
func (srv *Server) handlePodcastIngestionPolicy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}
	podcastID := strings.TrimSpace(r.FormValue("podcast_id"))
	policy := models.IngestionPolicy(strings.TrimSpace(r.FormValue("ingestion_policy")))
	if err := srv.store.SetPodcastIngestionPolicyWithFilters(r.Context(), podcastID, policy, r.FormValue("include_keywords"), r.FormValue("exclude_keywords")); err != nil {
		http.Error(w, "更新自动摄取策略失败："+err.Error(), http.StatusBadRequest)
		return
	}
	// B08：处理深度（只提取知识 / 知识+DJ）与策略一起保存；只影响之后入队的新意图。
	if depth := strings.TrimSpace(r.FormValue("processing_depth")); depth != "" {
		if err := srv.store.SetPodcastProcessingDepth(r.Context(), podcastID, models.ProcessingDepth(depth)); err != nil {
			http.Error(w, "更新处理深度失败："+err.Error(), http.StatusBadRequest)
			return
		}
	}
	http.Redirect(w, r, "/podcasts/"+podcastID, http.StatusSeeOther)
}
func (srv *Server) handleUploads(w http.ResponseWriter, r *http.Request) {
	us, _ := srv.store.ListUploads(r.Context())
	srv.tmpl.Render(w, "uploads.html", map[string]any{"Uploads": us})
}
func (srv *Server) handleUploadNew(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		// 从发现页跳转过来的单集链接自动带入链接导入入口，避免重复粘贴。
		linkURL := strings.TrimSpace(r.URL.Query().Get("url"))
		if safehttp.ValidateURL(linkURL) != nil {
			linkURL = ""
		}
		srv.tmpl.Render(w, "upload_new.html", map[string]any{"CSRF": auth.CSRFValue(r), "LinkURL": linkURL})
		return
	}
	// 限制大小 200MB
	r.Body = http.MaxBytesReader(w, r.Body, 200<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		srv.tmpl.Render(w, "upload_new.html", map[string]any{"Error": "上传失败: " + err.Error(), "CSRF": auth.CSRFValue(r)})
		return
	}
	file, header, err := r.FormFile("audio")
	if err != nil {
		srv.tmpl.Render(w, "upload_new.html", map[string]any{"Error": "请选择音频文件", "CSRF": auth.CSRFValue(r)})
		return
	}
	defer file.Close()
	if !isAllowedAudio(header.Filename, header.Header.Get("Content-Type")) {
		srv.tmpl.Render(w, "upload_new.html", map[string]any{"Error": "仅支持 mp3/m4a/wav", "CSRF": auth.CSRFValue(r)})
		return
	}
	up, err := srv.store.CreateUpload(r.Context(), header.Filename, header.Header.Get("Content-Type"), header.Size)
	if err != nil {
		srv.tmpl.Render(w, "upload_new.html", map[string]any{"Error": "保存失败", "CSRF": auth.CSRFValue(r)})
		return
	}
	// 音频持久化到临时目录（worker 从这里读，处理后保留以便重试）
	if err := saveUploadFile(srv.cfg.TempDir, up.ID, file); err != nil {
		srv.tmpl.Render(w, "upload_new.html", map[string]any{"Error": "存储音频失败", "CSRF": auth.CSRFValue(r)})
		return
	}
	http.Redirect(w, r, "/sources/upload/"+up.ID, http.StatusSeeOther)
}

// handleUploadLink 从链接（直接音频、YouTube、小宇宙等）导入音频，之后与手动上传走同一条流水线。
func (srv *Server) handleUploadLink(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Redirect(w, r, "/uploads/new", http.StatusSeeOther)
		return
	}
	fail := func(msg string) {
		srv.tmpl.Render(w, "upload_new.html", map[string]any{"LinkError": msg, "CSRF": auth.CSRFValue(r)})
	}
	res, err := srv.importLink(r.Context(), r.FormValue("url"))
	if err != nil {
		fail(err.Error())
		return
	}
	defer os.Remove(res.Path)
	src, err := os.Open(res.Path)
	if err != nil {
		fail("读取导入的音频失败")
		return
	}
	defer src.Close()
	up, err := srv.store.CreateUpload(r.Context(), res.Filename, res.ContentType, res.Size)
	if err != nil {
		fail("保存失败")
		return
	}
	// 音频落盘失败时删除刚创建的 upload 记录，避免留下指向不存在文件的空记录。
	if err := saveUploadFile(srv.cfg.TempDir, up.ID, src); err != nil {
		if derr := srv.store.DeleteUpload(r.Context(), up.ID); derr != nil {
			fail("存储音频失败，且清理上传记录失败：" + derr.Error())
			return
		}
		fail("存储音频失败")
		return
	}
	if res.Description != "" || res.Author != "" || res.ThumbnailURL != "" || res.SourceURL != "" {
		if err := srv.store.UpdateUploadImportMeta(r.Context(), up.ID, models.UploadImportMeta{
			Description: res.Description, Author: res.Author, ThumbnailURL: res.ThumbnailURL, SourceURL: res.SourceURL,
		}); err != nil {
			// 元数据保存失败时回滚记录与已落盘文件，避免留下状态不一致的半成品。
			_ = srv.store.DeleteUpload(r.Context(), up.ID)
			_ = os.Remove(uploadFilePath(srv.cfg.TempDir, up.ID))
			fail("保存来源信息失败：" + err.Error())
			return
		}
	}
	http.Redirect(w, r, "/sources/upload/"+up.ID, http.StatusSeeOther)
}

func isAllowedAudio(name, contentType string) bool {
	for _, ext := range []string{".mp3", ".m4a", ".wav"} {
		if strings.HasSuffix(strings.ToLower(name), ext) {
			return true
		}
	}
	return strings.HasPrefix(contentType, "audio/")
}
