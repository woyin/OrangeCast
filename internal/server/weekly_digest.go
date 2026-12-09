package server

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/woyin/orangecast/internal/auth"
	"github.com/woyin/orangecast/internal/notesync"
	"github.com/woyin/orangecast/internal/store"
)

const weeklyExportPath = "/review/weekly-export"

func weeklyExportDays(value string) (int, error) {
	if value == "" {
		return 7, nil
	}
	days, err := strconv.Atoi(value)
	if err != nil || days < 1 || days > 90 {
		return 0, fmt.Errorf("回顾天数必须是 1 至 90 的整数")
	}
	return days, nil
}

func weeklyDigestFilename(in notesync.WeeklyDigestInput) string {
	return fmt.Sprintf("orangecast-weekly-%dd-%s.md", in.WindowDays, in.GeneratedAt.UTC().Format("20060102T150405Z"))
}

func (srv *Server) handleWeeklyExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	days, err := weeklyExportDays(r.URL.Query().Get("days"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	in, err := srv.loadWeeklyDigest(r.Context(), days, time.Now().UTC().Truncate(time.Second))
	if err != nil {
		http.Error(w, "读取每周学习摘要失败", http.StatusInternalServerError)
		return
	}
	markdown := notesync.BuildWeeklyDigestMarkdown(in)
	if r.URL.Query().Get("format") == "markdown" {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", weeklyDigestFilename(in)))
		_, _ = fmt.Fprint(w, markdown)
		return
	}
	data := map[string]any{
		"Days": days, "Markdown": markdown, "CSRF": auth.CSRFValue(r),
		"GeneratedAt": in.GeneratedAt.Format(time.RFC3339), "PreviewHash": fmt.Sprintf("%x", sha256.Sum256([]byte(markdown))),
		"Message": r.URL.Query().Get("sync_msg"),
	}
	if srv.tmpl.Render(w, "weekly_export.html", data) != nil {
		http.Error(w, "渲染每周学习摘要失败", http.StatusInternalServerError)
	}
}

func (srv *Server) handleWeeklyExportSync(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	target := r.PostFormValue("target")
	if problem := srv.weeklySyncTargetProblem(target); problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return
	}
	days, err := weeklyExportDays(r.PostFormValue("days"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	generatedAt, err := time.Parse(time.RFC3339, r.PostFormValue("generated_at"))
	if err != nil || generatedAt.After(time.Now()) || r.PostFormValue("preview_hash") == "" {
		http.Error(w, "请先预览每周学习摘要", http.StatusBadRequest)
		return
	}
	in, err := srv.loadWeeklyDigest(r.Context(), days, generatedAt)
	if err != nil {
		http.Error(w, "读取每周学习摘要失败", http.StatusInternalServerError)
		return
	}
	markdown := notesync.BuildWeeklyDigestMarkdown(in)
	if fmt.Sprintf("%x", sha256.Sum256([]byte(markdown))) != r.PostFormValue("preview_hash") {
		http.Error(w, "摘要内容已变化，请重新预览后再同步", http.StatusConflict)
		return
	}
	var message string
	switch target {
	case "obsidian":
		path, err := notesync.WriteWeeklyDigestToObsidian(srv.cfg.ObsidianExportDir, weeklyDigestFilename(in), markdown)
		if err != nil {
			http.Error(w, "写入 Obsidian 失败："+err.Error(), http.StatusInternalServerError)
			return
		}
		message = "已写入 Obsidian：" + filepath.Base(path)
	case "readwise":
		highlights := notesync.WeeklyDigestReadwiseHighlights(in)
		if len(highlights) == 0 {
			http.Error(w, "没有可推送到 Readwise 的高光", http.StatusBadRequest)
			return
		}
		result, err := srv.readwise.Push(r.Context(), highlights)
		if err != nil {
			http.Error(w, "推送到 Readwise 失败："+err.Error(), http.StatusBadGateway)
			return
		}
		message = fmt.Sprintf("已推送 %d 条高光到 Readwise", result.Sent)
	case "notion":
		result, err := srv.notion.PushPage(r.Context(), notesync.NotionPageInput{
			Title: "每周学习摘要 · " + in.GeneratedAt.Format(time.DateOnly), Notes: []string{markdown},
		})
		if err != nil {
			http.Error(w, "同步到 Notion 失败："+err.Error(), http.StatusBadGateway)
			return
		}
		message = "已在 Notion 新建页面：" + result.PageURL
	}
	query := url.Values{"days": {strconv.Itoa(days)}, "sync_msg": {message}}
	http.Redirect(w, r, weeklyExportPath+"?"+query.Encode(), http.StatusSeeOther)
}

func (srv *Server) weeklySyncTargetProblem(target string) string {
	switch target {
	case "obsidian":
		if strings.TrimSpace(srv.cfg.ObsidianExportDir) == "" {
			return "未配置 OBSIDIAN_EXPORT_DIR"
		}
	case "readwise":
		if srv.readwise == nil || strings.TrimSpace(srv.readwise.Token) == "" {
			return "未配置 READWISE_TOKEN"
		}
	case "notion":
		if srv.notion == nil || strings.TrimSpace(srv.notion.Token) == "" || strings.TrimSpace(srv.notion.DatabaseID) == "" {
			return "未配置 NOTION_TOKEN 或 NOTION_DATABASE_ID"
		}
	default:
		return "未知同步目标。请选择 Obsidian、Readwise 或 Notion。"
	}
	return ""
}

func (srv *Server) loadWeeklyDigest(ctx context.Context, days int, generatedAt time.Time) (notesync.WeeklyDigestInput, error) {
	in := notesync.WeeklyDigestInput{
		WindowDays: days, Since: generatedAt.AddDate(0, 0, -days), GeneratedAt: generatedAt, PublicURL: srv.cfg.PublicURL,
	}
	since, until := in.Since.UTC().Format(time.DateTime), generatedAt.UTC().Format(time.DateTime)
	const excerptPageSize = 500
	excerpts, err := srv.store.ListLearningExcerpts(ctx, excerptPageSize)
	if err != nil {
		return in, err
	}
snipPages:
	for offset := excerptPageSize; ; offset += excerptPageSize {
		for _, excerpt := range excerpts {
			if excerpt.CreatedAt < since {
				break snipPages
			}
			if excerpt.CreatedAt > until {
				continue
			}
			text, _, citation, _ := srv.excerptEvidence(ctx, excerpt.LearningExcerpt, excerpt.SnapshotVersion, "")
			in.Snips = append(in.Snips, notesync.WeeklySnipItem{SourceTitle: excerpt.SourceTitle, Text: text,
				Note: excerpt.Note, CitationURL: citation, StartSeconds: excerpt.StartSeconds})
		}
		if len(excerpts) < excerptPageSize {
			break
		}
		excerpts, err = srv.store.SearchLearningExcerpts(ctx, "", "", excerptPageSize, offset)
		if err != nil {
			return in, err
		}
	}
	in.Notes, err = srv.weeklyOwnerNotes(ctx, since, until)
	if err != nil {
		return in, err
	}
	articles, err := srv.store.ListKnowledgeArticles(ctx)
	if err != nil {
		return in, err
	}
	const articlePageSize = 100 // ListKnowledgeArticles returns at most 100 records.
	for page := 2; len(articles) == (page-1)*articlePageSize; page++ {
		more, err := srv.store.ListKnowledgeArticlesPage(ctx, store.KnowledgeListQuery{Page: page, PerPage: articlePageSize})
		if err != nil {
			return in, err
		}
		articles = append(articles, more.Items...)
		if len(articles) >= more.Total {
			break
		}
	}
	for _, article := range articles {
		if article.UpdatedAt < since || article.UpdatedAt > until || (article.Status != "ready" && article.PassedRevision == 0) {
			continue
		}
		link := "/knowledge-articles/" + url.PathEscape(article.ID)
		title := article.Title
		if article.PassedRevision > 0 {
			revision, err := srv.store.GetKnowledgeRevision(ctx, article.ID, article.PassedRevision)
			if err != nil {
				return in, err
			}
			title = revision.Title
			link += "?revision=" + strconv.Itoa(article.PassedRevision)
		}
		in.Articles = append(in.Articles, notesync.WeeklyArticleItem{Title: title, URL: link})
	}
	return in, nil
}

func (srv *Server) weeklyOwnerNotes(ctx context.Context, since, until string) ([]notesync.WeeklyNoteItem, error) {
	rows, err := srv.store.DB.QueryContext(ctx, `SELECT id,content FROM owner_notes
		WHERE updated_at >= ? AND updated_at <= ? ORDER BY updated_at DESC,id DESC`, since, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var notes []notesync.WeeklyNoteItem
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, err
		}
		notes = append(notes, notesync.WeeklyNoteItem{Text: text, URL: "/notes/" + url.PathEscape(id) + "/history"})
	}
	return notes, rows.Err()
}
