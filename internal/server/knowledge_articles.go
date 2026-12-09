package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/woyin/orangecast/internal/auth"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

// StartKnowledgeArticles runs the explicitly enabled automatic-article scheduler.
func (srv *Server) StartKnowledgeArticles(ctx context.Context) {
	go func() {
		if err := srv.RunKnowledgeUpdates(ctx); err != nil {
			log.Printf("文章更新: %v", err)
		}
		if err := srv.RunKnowledgeArticles(ctx); err != nil {
			log.Printf("自动知识文章: %v", err)
		}
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := srv.RunKnowledgeUpdates(ctx); err != nil {
					log.Printf("文章更新: %v", err)
				}
				if err := srv.RunKnowledgeArticles(ctx); err != nil {
					log.Printf("自动知识文章: %v", err)
				}
			}
		}
	}()
}

// RunKnowledgeArticles scans the bounded existing library when automation is enabled.
func (srv *Server) RunKnowledgeArticles(ctx context.Context) error {
	settings, err := srv.store.GetKnowledgeArticleSettings(ctx)
	if err != nil || !settings.Enabled {
		return err
	}
	if !srv.cfg.PodAvailable() {
		return fmt.Errorf("POD_* 配置不完整，自动文章暂停")
	}
	profile, err := srv.store.EnsureDefaultEditorialProfile(ctx)
	if err != nil {
		return err
	}
	if settings.QuestionID != "" {
		q, e := srv.store.GetLearningQuestion(ctx, settings.QuestionID)
		if e != nil {
			return e
		}
		if q.Status != "active" {
			return nil
		}
	}
	_, _, err = srv.enqueueKnowledgeArticleScope(ctx, profile.ID, true, store.KnowledgeScope{QuestionID: settings.QuestionID})
	return err
}

func (srv *Server) enqueueKnowledgeArticle(ctx context.Context, profileID string, automatic bool) (*store.KnowledgeArticleRecord, bool, error) {
	if !srv.cfg.PodAvailable() {
		return nil, false, fmt.Errorf("请在 .env 配置 POD_BASE_URL、POD_API_KEY、POD_MODEL 并重启")
	}
	return srv.enqueueKnowledgeArticleScope(ctx, profileID, automatic, store.KnowledgeScope{})
}
func (srv *Server) enqueueKnowledgeArticleScope(ctx context.Context, profileID string, automatic bool, scope store.KnowledgeScope) (*store.KnowledgeArticleRecord, bool, error) {
	if isUnscopedKnowledgeQuestion(scope) {
		a, err := srv.existingArticleForQuestion(ctx, profileID, scope)
		if a != nil || err != nil {
			return a, false, err
		}
	}
	if automatic {
		id, err := srv.store.NextAutomaticKnowledgeCandidateForQuestion(ctx, profileID, scope.QuestionID)
		if err != nil {
			return nil, false, err
		}
		if id != "" {
			return srv.store.StartKnowledgeCandidate(ctx, id, true)
		}
	}
	req, last, latest, err := srv.store.BuildKnowledgeDiscoveryRequest(ctx, profileID, "pod", scope, automatic)
	if err != nil {
		return nil, false, err
	}
	req.ReviewModel = srv.cfg.KnowledgeReviewModel()
	req.StageConfigs = provider.FreezeKnowledgeStageConfigs(srv.cfg.KnowledgeStageModels())
	if automatic {
		settings, err := srv.store.GetKnowledgeArticleSettings(ctx)
		if err != nil {
			return nil, false, err
		}
		if !store.KnowledgeDebounceReady(latest, settings.DebounceMinutes, time.Now()) {
			return nil, false, nil
		}
	}
	return srv.reserveScopedKnowledgeArticle(ctx, profileID, automatic, scope, req, last)
}

func (srv *Server) reserveScopedKnowledgeArticle(ctx context.Context, profileID string, automatic bool, scope store.KnowledgeScope, req provider.KnowledgeArticleRequest, last int64) (*store.KnowledgeArticleRecord, bool, error) {
	if len(req.Materials) < 2 && automatic {
		if scope.QuestionID != "" {
			return nil, false, nil
		}
		_, err := srv.store.DB.ExecContext(ctx, `INSERT INTO knowledge_discovery_cursors(profile_id,last_seq) VALUES(?,?) ON CONFLICT(profile_id) DO UPDATE SET last_seq=MAX(last_seq,excluded.last_seq)`, profileID, last)
		return nil, false, err
	}
	batch, err := srv.store.EnsureKnowledgeDiscoveryBatch(ctx, profileID, "pod", srv.cfg.PodModel, req, last, automatic)
	if err != nil {
		return nil, false, err
	}
	if batch.ArticleID != "" {
		v, err := srv.store.GetKnowledgeArticle(ctx, batch.ArticleID)
		return v, false, err
	}
	req.DiscoveryBatchID = batch.ID
	return srv.store.ReserveKnowledgeArticle(ctx, profileID, "pod", srv.cfg.PodModel, req, automatic)
}

func isUnscopedKnowledgeQuestion(scope store.KnowledgeScope) bool {
	return scope.QuestionID != "" && !scope.ExploreHistory && scope.PodcastID == "" && scope.SourceID == "" && scope.Theme == "" && scope.From == "" && scope.Until == "" && len(scope.MaterialIDs) == 0
}

func (srv *Server) existingArticleForQuestion(ctx context.Context, profileID string, scope store.KnowledgeScope) (*store.KnowledgeArticleRecord, error) {
	q, err := srv.store.GetLearningQuestion(ctx, scope.QuestionID)
	if err != nil {
		return nil, err
	}
	if scope.ExpectedQuestionRevision > 0 && q.Revision != scope.ExpectedQuestionRevision {
		return nil, store.ErrConflict
	}
	a, err := srv.store.KnowledgeArticleForQuestion(ctx, profileID, scope.QuestionID)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, nil
	}
	if scope.WritingMode != "" {
		var existing provider.KnowledgeArticleRequest
		if json.Unmarshal([]byte(a.InputJSON), &existing) != nil {
			return nil, fmt.Errorf("文章冻结输入损坏")
		}
		mode := "synthesis"
		if existing.WritingPurpose != nil {
			mode = existing.WritingPurpose.Mode
		}
		if scope.WritingMode != mode {
			return nil, fmt.Errorf("该学习问题已有文章，请在文章页明确创建用途新修订")
		}
	}
	if !knowledgeArticleInProgress(a.Status) {
		if _, _, err = srv.store.ReserveKnowledgeUpdateProposal(ctx, a.ID, a.WorkingRevision, srv.cfg.KnowledgeStageModels()); err != nil {
			return nil, err
		}
	}
	return a, nil
}

func knowledgeArticleInProgress(status string) bool {
	switch status {
	case "discover", "select", "write", "review", "revise", "review_final", "awaiting_plan":
		return true
	default:
		return false
	}
}

func (srv *Server) handleKnowledgeArticles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "方法不允许", 405)
		return
	}
	srv.renderKnowledgeArticles(w, r, 0, "", "")
}

func (srv *Server) renderKnowledgeArticles(w http.ResponseWriter, r *http.Request, status int, message, action string) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "读取筛选条件失败", 400)
		return
	}
	records, err := srv.store.ListKnowledgeArticlesPage(r.Context(), knowledgeListQuery(r, "article"))
	if err != nil {
		http.Error(w, "读取文章失败", 500)
		return
	}
	settings, err := srv.store.GetKnowledgeArticleSettings(r.Context())
	if err != nil {
		http.Error(w, "读取自动化设置失败", 500)
		return
	}
	materials, e := srv.store.SearchKnowledge(r.Context(), store.KnowledgeSearchQuery{Kind: "materials", PerPage: 100})
	if e != nil {
		http.Error(w, "读取材料失败", 500)
		return
	}
	var nextCursor int64
	if e := srv.store.DB.QueryRowContext(r.Context(), `SELECT COALESCE(MAX(last_seq),0) FROM knowledge_discovery_batches WHERE scope_json LIKE '%"ExploreHistory":true%'`).Scan(&nextCursor); e != nil {
		http.Error(w, "读取探索进度失败", 500)
		return
	}
	candidates, err := srv.store.ListKnowledgeTopicCandidatesPage(r.Context(), knowledgeListQuery(r, "candidate"))
	if err != nil {
		http.Error(w, "读取候选方向失败", 500)
		return
	}
	sources, err := srv.store.SearchKnowledgeSources(r.Context(), knowledgeListQuery(r, "source"), r.Form.Get("source"))
	if err != nil {
		http.Error(w, "读取来源范围失败", 500)
		return
	}
	podcasts, err := srv.store.ListPodcasts(r.Context())
	if err != nil {
		http.Error(w, "读取节目失败", 500)
		return
	}
	selected := map[string]bool{}
	for _, id := range r.Form["material"] {
		selected[id] = true
	}
	if status != 0 {
		w.WriteHeader(status)
	}
	questions, err := srv.store.ListLearningQuestions(r.Context(), "", "")
	if err != nil {
		http.Error(w, "读取学习问题失败", 500)
		return
	}
	selectedQuestionSetting := settings.QuestionID
	if action == "settings" {
		selectedQuestionSetting = r.Form.Get("question_id")
	}
	knownQuestions := map[string]bool{}
	for _, q := range questions {
		knownQuestions[q.ID] = true
	}
	for _, id := range []string{settings.QuestionID, r.Form.Get("question_id"), r.Form.Get("list_question")} {
		if id != "" && !knownQuestions[id] {
			q, e := srv.store.GetLearningQuestion(r.Context(), id)
			if e == nil {
				questions = append(questions, q)
				knownQuestions[id] = true
			} else if !errors.Is(e, store.ErrNotFound) {
				http.Error(w, "读取选定问题失败", 500)
				return
			}
		}
	}
	unknownWritingMode := false
	if submitted := r.Form.Get("writing_mode"); submitted != "" {
		_, modeErr := provider.FreezeWritingPurpose(submitted)
		unknownWritingMode = modeErr != nil
	}
	if err := srv.tmpl.Render(w, "knowledge_articles.html", map[string]any{"UnknownWritingMode": unknownWritingMode, "WritingModes": provider.WritingModes(), "SelectedQuestionSetting": selectedQuestionSetting, "Questions": questions, "Form": r.Form, "ErrorAction": action, "Error": message, "SelectedMaterials": selected, "Materials": materials.Hits, "NextCursor": nextCursor, "Candidates": candidates.Items, "CandidatePage": knowledgeListView(r, "candidate", candidates.Page, candidates.PerPage, candidates.Total), "Sources": sources.Items, "SourcePage": knowledgeListView(r, "source", sources.Page, sources.PerPage, sources.Total), "SourceMissing": sources.SelectedUnavailable, "Podcasts": podcasts, "Articles": records.Items, "ArticlePage": knowledgeListView(r, "article", records.Page, records.PerPage, records.Total), "Settings": settings, "Available": srv.cfg.PodAvailable(), "Model": srv.cfg.PodModel, "CSRF": auth.CSRFValue(r)}); err != nil {
		http.Error(w, "渲染文章列表失败", 500)
	}
}

func (srv *Server) handleKnowledgeArticleGenerate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "方法不允许", 405)
		return
	}
	if !srv.cfg.PodAvailable() {
		message := "请在 .env 配置 POD_BASE_URL、POD_API_KEY、POD_MODEL 并重启"
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			http.Error(w, message, 400)
		} else {
			srv.renderKnowledgeArticles(w, r, 400, message, "generate")
		}
		return
	}
	profile, err := srv.store.EnsureDefaultEditorialProfile(r.Context())
	if err != nil {
		http.Error(w, "读取默认文章偏好失败", 500)
		return
	}
	scope := store.KnowledgeScope{WritingMode: r.FormValue("writing_mode"), QuestionID: r.FormValue("question_id"), PodcastID: r.FormValue("podcast"), Theme: r.FormValue("theme"), From: r.FormValue("from"), Until: r.FormValue("until"), ExploreHistory: r.FormValue("explore_history") == "on"}
	if r.FormValue("writing_options_present") == "1" {
		preview := r.FormValue("preview_writing_plan") == "on"
		scope.PreviewWritingPlan = &preview
	}
	if source := strings.SplitN(r.FormValue("source"), ":", 2); len(source) == 2 {
		scope.SourceType, scope.SourceID = source[0], source[1]
	}
	scope.HistoryCursor, _ = strconv.ParseInt(r.FormValue("history_cursor"), 10, 64)
	_ = r.ParseForm()
	scope.MaterialIDs = r.Form["material"]
	article, _, err := srv.enqueueKnowledgeArticleScope(r.Context(), profile.ID, false, scope)
	if err != nil {
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			http.Error(w, runPublicError(err.Error()), 400)
		} else {
			srv.renderKnowledgeArticles(w, r, 400, err.Error(), "generate")
		}
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"redirect": "/knowledge-articles/" + article.ID})
		return
	}
	http.Redirect(w, r, "/knowledge-articles/"+article.ID, http.StatusSeeOther)
}

func (srv *Server) handleKnowledgeArticleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "方法不允许", 405)
		return
	}
	daily, e1 := strconv.Atoi(r.FormValue("daily_limit"))
	debounce, e2 := strconv.Atoi(r.FormValue("debounce_minutes"))
	settings := store.KnowledgeArticleSettings{Enabled: r.FormValue("enabled") == "on", DailyLimit: daily, DebounceMinutes: debounce, Audience: r.FormValue("audience"), Style: r.FormValue("style"), WritingMode: r.FormValue("writing_mode"), PreviewWritingPlan: r.FormValue("preview_writing_plan") == "on", QuestionID: r.FormValue("question_id")}
	if _, present := r.Form["writing_mode"]; !present {
		previous, getErr := srv.store.GetKnowledgeArticleSettings(r.Context())
		if getErr != nil {
			http.Error(w, "读取文章偏好失败", 500)
			return
		}
		settings.WritingMode, settings.PreviewWritingPlan = previous.WritingMode, previous.PreviewWritingPlan
	}
	if e1 != nil || e2 != nil {
		srv.renderKnowledgeArticles(w, r, 400, "频率必须为整数", "settings")
		return
	}
	if settings.Enabled && !srv.cfg.PodAvailable() {
		srv.renderKnowledgeArticles(w, r, 400, "POD_* 配置不完整，无法开启自动生成", "settings")
		return
	}
	if err := srv.store.SetKnowledgeArticleSettings(r.Context(), settings); err != nil {
		srv.renderKnowledgeArticles(w, r, 400, err.Error(), "settings")
		return
	}
	http.Redirect(w, r, "/knowledge-articles", http.StatusSeeOther)
}

func (srv *Server) handleKnowledgeArticleRetry(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "方法不允许", 405)
		return
	}
	id := r.FormValue("article_id")
	if err := srv.store.RetryKnowledgeArticle(r.Context(), id); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	http.Redirect(w, r, "/knowledge-articles/"+id, http.StatusSeeOther)
}

type knowledgeArticleView struct {
	Kind, Text, ID string
	RichHTML       template.HTML
	Links          []knowledgeMaterialLink
}
type knowledgeMaterialLink struct{ Label, Href, Preview, Kind string }

func knowledgeArticleViews(req provider.KnowledgeArticleRequest, blocks []provider.KnowledgeBlock) []knowledgeArticleView {
	materials := map[string]provider.KnowledgeMaterial{}
	for _, m := range req.Materials {
		materials[m.ID] = m
	}
	labels := map[string]string{"source": "来源整理", "reflection": "个人笔记", "synthesis": "AI 综合"}
	views := make([]knowledgeArticleView, 0, len(blocks))
	for _, b := range blocks {
		v := knowledgeArticleView{ID: b.ID, Kind: labels[b.Kind], Text: b.Text, RichHTML: template.HTML(wechatRichText(b.Text))}
		for _, id := range b.MaterialIDs {
			m, ok := materials[id]
			if !ok {
				continue
			}
			title := m.SourceTitle
			if title == "" {
				title = "个人笔记"
			}
			href := ""
			if m.SnapshotID != "" {
				if m.NoPosition {
					href = "/evidence/" + m.SnapshotID
				} else if m.SourceType == "document" {
					href = fmt.Sprintf("/evidence/%s?position=%.0f", m.SnapshotID, m.Position)
				} else {
					href = fmt.Sprintf("/evidence/%s?t=%.1f", m.SnapshotID, m.Position)
				}
			} else {
				href = sourceHref(models.SourceType(m.SourceType), m.SourceID, 0)
			}
			preview := m.Content + "\n\n" + m.Evidence
			if m.PreviousContent != "" {
				preview = "先前个人记录：" + m.PreviousContent + "\n\n当前记录：" + preview
			}
			v.Links = append(v.Links, knowledgeMaterialLink{Label: title, Href: href, Preview: preview, Kind: m.Kind})
		}
		views = append(views, v)
	}
	return views
}

func (srv *Server) handleKnowledgeArticleDetail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "方法不允许", 405)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/knowledge-articles/")
	download := strings.HasSuffix(id, "/download")
	id = strings.TrimSuffix(id, "/download")
	article, err := srv.store.GetKnowledgeArticle(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("state") == "1" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(article)
		return
	}
	view := srv.loadKnowledgeArticleView(w, r, article)
	if view == nil {
		return
	}
	views := knowledgeArticleViews(view.request, view.blocks)
	if download {
		srv.downloadKnowledgeArticle(w, r, article, view, views)
		return
	}
	data := map[string]any{"WritingModes": provider.WritingModes(), "WritingPurpose": view.request.WritingPurpose, "Exclusions": view.request.Exclusions, "Article": article, "Selected": view.selected, "SelectedRevision": view.revision, "EvidenceState": view.evidenceState, "EvidenceReason": view.evidenceReason, "Blocks": views, "Issues": view.issues, "Topics": view.topics}
	revisions, ok := srv.loadKnowledgeArticleHistory(w, r, article.ID, data)
	if !ok || !srv.loadKnowledgeArticleEditor(w, r, article, view, data) {
		return
	}
	data["Diffs"] = knowledgeDiffs(revisions)
	data["CSRF"] = auth.CSRFValue(r)
	srv.renderKnowledgeArticleDetail(w, r, article.ID, view.request, data)
}

type knowledgeArticleDetailView struct {
	revision                      int
	selected                      *store.KnowledgeRevision
	evidenceState, evidenceReason string
	request                       provider.KnowledgeArticleRequest
	blocks                        []provider.KnowledgeBlock
	issues                        []string
	topics                        []provider.KnowledgeTopic
}

func (srv *Server) loadKnowledgeArticleView(w http.ResponseWriter, r *http.Request, article *store.KnowledgeArticleRecord) *knowledgeArticleDetailView {
	view := &knowledgeArticleDetailView{}
	var err error
	view.revision = article.PassedRevision
	if view.revision == 0 {
		view.revision = article.WorkingRevision
	}
	if value := r.URL.Query().Get("revision"); value != "" {
		number, e := strconv.Atoi(value)
		if e != nil || number < 1 {
			http.Error(w, "无效修订", 400)
			return nil
		}
		view.revision = number
	}
	if view.revision > 0 {
		view.selected, err = srv.store.GetKnowledgeRevision(r.Context(), article.ID, view.revision)
		if err != nil {
			http.NotFound(w, r)
			return nil
		}
		view.evidenceState, view.evidenceReason, err = srv.store.KnowledgeEvidenceState(r.Context(), article, view.selected)
		if err != nil {
			http.Error(w, "读取依据状态失败", 500)
			return nil
		}
	}
	if json.Unmarshal([]byte(article.InputJSON), &view.request) != nil || json.Unmarshal([]byte(article.BlocksJSON), &view.blocks) != nil || json.Unmarshal([]byte(article.IssuesJSON), &view.issues) != nil || json.Unmarshal([]byte(article.TopicsJSON), &view.topics) != nil {
		http.Error(w, "文章数据损坏", 500)
		return nil
	}
	if view.selected != nil {
		if json.Unmarshal([]byte(view.selected.InputJSON), &view.request) != nil || json.Unmarshal([]byte(view.selected.BlocksJSON), &view.blocks) != nil {
			http.Error(w, "修订数据损坏", 500)
			return nil
		}
	}
	return view
}

func (srv *Server) downloadKnowledgeArticle(w http.ResponseWriter, r *http.Request, article *store.KnowledgeArticleRecord, view *knowledgeArticleDetailView, views []knowledgeArticleView) {
	if (view.selected != nil && (!view.selected.Passed || view.evidenceState != "valid")) || (view.selected == nil && article.Status != "ready") {
		http.Error(w, "文章尚未通过审校，暂不能下载", 409)
		return
	}
	title := article.Title
	if view.selected != nil {
		title = view.selected.Title
	}
	if err := provider.ValidateKnowledgeBlocks(title, view.blocks, view.request.Materials); err != nil {
		http.Error(w, "正文依据契约失效："+err.Error(), 409)
		return
	}
	// Archived/removed/changed sources invalidate deliverability; snapshots do
	// not bypass a revoked source policy or changed personal note.
	usedIDs := map[string]bool{}
	for _, b := range view.blocks {
		for _, id := range b.MaterialIDs {
			usedIDs[id] = true
		}
	}
	var used []provider.KnowledgeMaterial
	for _, m := range view.request.Materials {
		if usedIDs[m.ID] {
			used = append(used, m)
		}
	}
	if err := srv.store.CheckKnowledgeMaterials(r.Context(), article.ProfileID, article.Provider, used); err != nil {
		http.Error(w, "来源或笔记已变化，需重新生成："+err.Error(), 409)
		return
	}
	var text strings.Builder
	text.WriteString("# " + title + "\n\n")
	for _, v := range views {
		text.WriteString("**" + v.Kind + "**\n\n" + v.Text + "\n\n")
		for _, link := range v.Links {
			text.WriteString("[" + link.Label + "](" + strings.TrimRight(srv.cfg.PublicURL, "/") + link.Href + ") ")
		}
		text.WriteString("\n\n")
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="knowledge-article-`+article.ID+`.md"`)
	_, _ = w.Write([]byte(text.String()))
}

func (srv *Server) loadKnowledgeArticleHistory(w http.ResponseWriter, r *http.Request, id string, data map[string]any) ([]*store.KnowledgeRevision, bool) {
	revisions, err := srv.store.ListKnowledgeRevisions(r.Context(), id)
	if err != nil {
		http.Error(w, "读取修订失败", 500)
		return nil, false
	}
	reviews, err := srv.store.ListKnowledgeReviews(r.Context(), id)
	if err != nil {
		http.Error(w, "读取审校失败", 500)
		return nil, false
	}
	feedback, err := srv.store.ListKnowledgeFeedback(r.Context(), id)
	if err != nil {
		http.Error(w, "读取反馈失败", 500)
		return nil, false
	}
	executions, err := srv.store.ListKnowledgeExecutions(r.Context(), id)
	if err != nil {
		http.Error(w, "读取执行记录失败", 500)
		return nil, false
	}
	data["Revisions"], data["Reviews"], data["Feedback"], data["Executions"] = revisions, reviews, feedback, executions
	return revisions, true
}

func (srv *Server) loadKnowledgeArticleEditor(w http.ResponseWriter, r *http.Request, article *store.KnowledgeArticleRecord, view *knowledgeArticleDetailView, data map[string]any) bool {
	workReq := view.request
	workBlocks := view.blocks
	workTitle := article.Title
	workHash := ""
	if view.selected != nil && view.revision == article.WorkingRevision {
		workHash = view.selected.ContentHash
	}
	if article.WorkingRevision > 0 && article.WorkingRevision != view.revision {
		working, e := srv.store.GetKnowledgeRevision(r.Context(), article.ID, article.WorkingRevision)
		if e != nil {
			http.Error(w, "读取工作稿失败", 500)
			return false
		}
		// Decode independently: shared purpose/question pointers and material
		// slices must not rewrite the selected historical request in memory.
		workReq = provider.KnowledgeArticleRequest{}
		workBlocks = nil
		if json.Unmarshal([]byte(working.InputJSON), &workReq) != nil || json.Unmarshal([]byte(working.BlocksJSON), &workBlocks) != nil {
			http.Error(w, "工作稿损坏", 500)
			return false
		}
		workTitle = working.Title
		workHash = working.ContentHash
	}
	library, _, err := srv.store.BuildKnowledgeArticleRequest(r.Context(), article.ProfileID, article.Provider)
	if err != nil {
		http.Error(w, "读取补充材料失败", 500)
		return false
	}
	materials := knowledgeEditorMaterials(workReq.Materials, library.Materials)
	data["EditBlocks"] = knowledgeEditorBlocks(workBlocks, materials, article.WorkingRevision)
	data["EditTitle"], data["WorkHash"], data["Materials"] = workTitle, workHash, materials
	data["WorkWritingPurpose"] = workReq.WritingPurpose
	return true
}

func knowledgeEditorMaterials(working, supplemental []provider.KnowledgeMaterial) []provider.KnowledgeMaterial {
	materials := append([]provider.KnowledgeMaterial(nil), working...)
	seen := map[string]bool{}
	for _, m := range materials {
		seen[m.ID] = true
	}
	for _, m := range supplemental {
		if !seen[m.ID] {
			materials = append(materials, m)
		}
	}
	return materials
}

func knowledgeEditorBlocks(workBlocks []provider.KnowledgeBlock, materials []provider.KnowledgeMaterial, revision int) []knowledgeEditBlock {
	editBlocks := make([]knowledgeEditBlock, 0, len(workBlocks))
	for i, block := range workBlocks {
		used := map[string]bool{}
		for _, id := range block.MaterialIDs {
			used[id] = true
		}
		var choices []knowledgeMaterialChoice
		for _, m := range materials {
			choices = append(choices, knowledgeMaterialChoice{Material: m, Selected: used[m.ID]})
		}
		editBlocks = append(editBlocks, knowledgeEditBlock{Block: block, Materials: choices, Key: knowledgeBlockKey(block, revision, i)})
	}
	return editBlocks
}

func (srv *Server) renderKnowledgeArticleDetail(w http.ResponseWriter, r *http.Request, id string, req provider.KnowledgeArticleRequest, data map[string]any) {
	plan, planErr := srv.store.GetKnowledgeWritingPlan(r.Context(), id)
	if planErr != nil && !errors.Is(planErr, store.ErrNotFound) {
		http.Error(w, "读取写作计划失败", 500)
		return
	}
	data["WritingPlan"] = plan
	data["Coverage"], data["Candidates"] = req.Coverage, req.Candidates
	updates, e := srv.store.ListKnowledgeUpdateProposals(r.Context(), id, "")
	if e != nil {
		http.Error(w, "读取更新提案失败", 500)
		return
	}
	data["Updates"] = updates
	data["Question"] = req.Question
	if req.Question != nil {
		current, e := srv.store.GetLearningQuestion(r.Context(), req.Question.ID)
		data["QuestionMissing"] = e != nil
		data["QuestionChanged"] = e == nil && current.Revision != req.Question.Revision
	}
	if err := srv.tmpl.Render(w, "knowledge_article.html", data); err != nil {
		http.Error(w, "渲染文章失败", 500)
	}
}

type knowledgeMaterialChoice struct {
	Material provider.KnowledgeMaterial
	Selected bool
}
type knowledgeEditBlock struct {
	Key       string
	Block     provider.KnowledgeBlock
	Materials []knowledgeMaterialChoice
}
type knowledgeRevisionDiff struct {
	From, To                                     int
	Before, After, MaterialBefore, MaterialAfter string
}

func knowledgeDiffs(revisions []*store.KnowledgeRevision) []knowledgeRevisionDiff {
	byNumber := map[int]*store.KnowledgeRevision{}
	for _, v := range revisions {
		byNumber[v.Revision] = v
	}
	var out []knowledgeRevisionDiff
	for _, v := range revisions {
		parent := byNumber[v.ParentRevision]
		if parent == nil {
			continue
		}
		out = append(out, knowledgeRevisionDiff{From: parent.Revision, To: v.Revision, Before: knowledgePlainText(parent.BlocksJSON), After: knowledgePlainText(v.BlocksJSON), MaterialBefore: knowledgeMaterialSummary(parent.InputJSON), MaterialAfter: knowledgeMaterialSummary(v.InputJSON)})
	}
	return out
}
func knowledgePlainText(raw string) string {
	var blocks []provider.KnowledgeBlock
	_ = json.Unmarshal([]byte(raw), &blocks)
	var text []string
	for _, b := range blocks {
		text = append(text, b.Text)
	}
	return strings.Join(text, "\n\n")
}
func knowledgeMaterialSummary(raw string) string {
	var req provider.KnowledgeArticleRequest
	_ = json.Unmarshal([]byte(raw), &req)
	var text []string
	for _, m := range req.Materials {
		text = append(text, m.Content)
	}
	return strings.Join(text, "\n")
}

func (srv *Server) handleKnowledgeArticleAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "方法不允许", 405)
		return
	}
	id := r.FormValue("article_id")
	article, err := srv.store.GetKnowledgeArticle(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	expected, e := strconv.Atoi(r.FormValue("expected_revision"))
	if e != nil || expected < 1 {
		http.Error(w, "缺少有效修订版本", 400)
		return
	}
	action := r.FormValue("action")
	if err := srv.applyKnowledgeArticleAction(r, article, id, expected, action); err != nil {
		srv.writeKnowledgeArticleActionError(w, r, article, err)
		return
	}
	target := fmt.Sprintf("/knowledge-articles/%s?revision=%d", id, article.WorkingRevision)
	if action == "plan_save" || action == "plan_confirm" {
		// A plan version is not a body revision; a pre-write article has no v0.
		target = "/knowledge-articles/" + id
	}
	if action == "save" || action == "revise_purpose" {
		fresh, _ := srv.store.GetKnowledgeArticle(r.Context(), id)
		target = fmt.Sprintf("/knowledge-articles/%s?revision=%d", id, fresh.WorkingRevision)
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"redirect": target})
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (srv *Server) applyKnowledgeArticleAction(r *http.Request, article *store.KnowledgeArticleRecord, id string, expected int, action string) error {
	var err error
	switch action {
	case "plan_save":
		_, err = srv.store.EditKnowledgeWritingPlanPurpose(r.Context(), id, expected, r.FormValue("plan_hash"), r.FormValue("outline"), r.FormValue("writing_mode"))
	case "plan_confirm":
		return srv.confirmKnowledgeArticlePlan(r, id, expected)
	case "revise_purpose":
		if !srv.cfg.PodAvailable() {
			err = fmt.Errorf("POD_* 配置不完整")
		} else {
			err = srv.store.QueueKnowledgePurposeRevision(r.Context(), id, expected, r.FormValue("writing_mode"), r.FormValue("instructions"), srv.cfg.KnowledgeReviewModel())
		}
	case "feedback":
		err = srv.store.RecordKnowledgeFeedback(r.Context(), id, expected, r.FormValue("category"), r.FormValue("comment"))
	case "review", "revise":
		if !srv.cfg.PodAvailable() {
			err = fmt.Errorf("POD_* 配置不完整")
		} else {
			err = srv.store.QueueKnowledgeRevision(r.Context(), id, expected, r.FormValue("instructions"), srv.cfg.KnowledgeReviewModel(), action == "revise")
		}
	case "save":
		return srv.saveKnowledgeArticleDraft(r, article, id, expected)
	default:
		err = store.ErrInvalidEditorialState
	}
	return err
}

func (srv *Server) confirmKnowledgeArticlePlan(r *http.Request, id string, expected int) error {
	plan, getErr := srv.store.GetKnowledgeWritingPlan(r.Context(), id)
	if getErr != nil {
		return getErr
	}
	if outline := r.FormValue("outline"); outline != "" && outline != plan.Request.Topic.Outline {
		return fmt.Errorf("大纲已修改，请先保存计划，再确认")
	}
	if mode := r.FormValue("writing_mode"); mode != "" && (plan.Request.WritingPurpose == nil || mode != plan.Request.WritingPurpose.Mode) {
		return fmt.Errorf("用途已修改，请先保存计划，再确认")
	}
	_, err := srv.store.ConfirmKnowledgeWritingPlan(r.Context(), id, expected, r.FormValue("plan_hash"))
	return err
}

func (srv *Server) saveKnowledgeArticleDraft(r *http.Request, article *store.KnowledgeArticleRecord, id string, expected int) error {
	working, getErr := srv.store.GetKnowledgeRevision(r.Context(), id, expected)
	if getErr != nil {
		return getErr
	}
	var req provider.KnowledgeArticleRequest
	if err := json.Unmarshal([]byte(working.InputJSON), &req); err != nil {
		return err
	}
	library, _, getErr := srv.store.BuildKnowledgeArticleRequest(r.Context(), article.ProfileID, article.Provider)
	if getErr != nil {
		return getErr
	}
	available := map[string]provider.KnowledgeMaterial{}
	for _, m := range req.Materials {
		available[m.ID] = m
	}
	for _, m := range library.Materials {
		available[m.ID] = m
	}
	blocks, used, err := parseKnowledgeDraftBlocks(r, working.BlocksJSON)
	if err != nil {
		return err
	}
	for _, mid := range r.Form["extra_material"] {
		used[mid] = true
	}
	req.Materials = nil
	for mid := range used {
		m, ok := available[mid]
		if !ok {
			return store.ErrInvalidEditorialState
		}
		req.Materials = append(req.Materials, m)
	}
	_, err = srv.store.SaveKnowledgeDraft(r.Context(), id, expected, r.FormValue("title"), blocks, req)
	return err
}

func parseKnowledgeDraftBlocks(r *http.Request, previousJSON string) ([]provider.KnowledgeBlock, map[string]bool, error) {
	if err := r.ParseForm(); err != nil {
		return nil, nil, err
	}
	texts := r.Form["block_text"]
	if len(texts) < 2 || len(texts) > 60 {
		return nil, nil, store.ErrInvalidEditorialState
	}
	var previousBlocks []provider.KnowledgeBlock
	if err := json.Unmarshal([]byte(previousJSON), &previousBlocks); err != nil {
		return nil, nil, err
	}
	purposeSections := map[string]string{}
	for _, block := range previousBlocks {
		purposeSections[block.ID] = block.PurposeSection
	}
	used := map[string]bool{}
	var blocks []provider.KnowledgeBlock
	for i, text := range texts {
		ids := r.Form[fmt.Sprintf("block_material_%d", i)]
		for _, mid := range ids {
			used[mid] = true
		}
		var quotes []provider.KnowledgeQuote
		if raw := r.FormValue(fmt.Sprintf("block_quotes_%d", i)); raw != "" {
			if json.Unmarshal([]byte(raw), &quotes) != nil {
				return nil, nil, store.ErrInvalidEditorialState
			}
		}
		blockID := r.FormValue(fmt.Sprintf("block_id_%d", i))
		purposeSection := purposeSections[blockID]
		if blockID == "" && i < len(previousBlocks) {
			purposeSection = previousBlocks[i].PurposeSection
		}
		blocks = append(blocks, provider.KnowledgeBlock{ID: blockID, PurposeSection: purposeSection, Text: text, Kind: r.FormValue(fmt.Sprintf("block_kind_%d", i)), MaterialIDs: ids, Quotes: quotes})
	}
	return blocks, used, nil
}

func (srv *Server) writeKnowledgeArticleActionError(w http.ResponseWriter, r *http.Request, article *store.KnowledgeArticleRecord, err error) {
	code := 400
	if errors.Is(err, store.ErrConflict) {
		code = 409
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		http.Error(w, err.Error(), code)
		return
	}
	w.WriteHeader(code)
	_ = srv.tmpl.Render(w, "knowledge_action_error.html", map[string]any{"Error": err.Error(), "Article": article, "DraftTitle": r.FormValue("title"), "DraftBlocks": r.Form["block_text"], "DraftOutline": r.FormValue("outline"), "DraftInstructions": r.FormValue("instructions"), "DraftWritingMode": r.FormValue("writing_mode")})
}

func (srv *Server) handleKnowledgeCandidate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "方法不允许", 405)
		return
	}
	v, _, err := srv.store.StartKnowledgeCandidate(r.Context(), r.FormValue("candidate"), false)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	http.Redirect(w, r, "/knowledge-articles/"+v.ID, 303)
}

func knowledgeListQuery(r *http.Request, kind string) store.KnowledgeListQuery {
	page, _ := strconv.Atoi(r.Form.Get(kind + "_page"))
	text := r.Form.Get("list_query")
	if kind == "source" {
		text = r.Form.Get("source_query")
	}
	return store.KnowledgeListQuery{QuestionID: r.FormValue("list_question"), Text: text, Status: r.Form.Get(kind + "_status"), Theme: r.Form.Get("list_theme"), Page: page, PerPage: 20}
}

type knowledgeListNavigation struct {
	Total, Page          int
	Previous, Next       string
	HasPrevious, HasNext bool
}

func knowledgeListView(r *http.Request, kind string, page, size, total int) knowledgeListNavigation {
	link := func(n int) string {
		values := url.Values{}
		// Preserve only list/scope fields; never put CSRF tokens or editor prose in URLs.
		for _, key := range []string{"article_page", "candidate_page", "source_page", "source_query", "list_query", "list_theme", "list_question", "question_id", "article_status", "candidate_status", "source", "podcast", "theme", "from", "until", "explore_history", "history_cursor", "material"} {
			if v := r.Form[key]; len(v) > 0 {
				values[key] = v
			}
		}
		values.Set(kind+"_page", strconv.Itoa(n))
		return "/knowledge-articles?" + values.Encode()
	}
	return knowledgeListNavigation{Total: total, Page: page, Previous: link(page - 1), Next: link(page + 1), HasPrevious: page > 1, HasNext: page*size < total}
}

func knowledgeBlockKey(block provider.KnowledgeBlock, revision, index int) string {
	if block.ID != "" {
		return block.ID
	}
	return fmt.Sprintf("legacy-revision-%d-block-%d", revision, index)
}
