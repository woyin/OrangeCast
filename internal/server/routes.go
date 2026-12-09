package server

import (
	"net/http"
	"strings"

	"github.com/woyin/orangecast/internal/auth"
)

// Router 装配全部路由。
//
// 路由装配是 Server 的外部接口：所有 URL、HTTP 方法、处理器和中间件
// 顺序都在这里保持稳定；具体 handler 的实现位于各职责文件中。
//
// 中间件顺序（由内向外）：
//
//	受保护路由：RequireAuth（未登录 401/303）→ CSRFProtect（状态变更校验）
//	公开路由（登录/认领/登出）：CSRFProtect（防登录 CSRF）
//
// 因此未认证的 /api POST 先得到 401，认证后缺 token 的 POST 得到 403。
func (srv *Server) Router() http.Handler {
	mux := http.NewServeMux()
	srv.registerStaticRoutes(mux)
	srv.registerPublicRoutes(mux)
	privateRoutes := auth.RequireAuth(srv.store)(auth.CSRFProtect(srv.protectedRoutes()))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path == "/api/voice-notes/upload" {
			r.Body = http.MaxBytesReader(w, r.Body, (20<<20)+(64<<10))
		}
		if (strings.HasPrefix(r.URL.Path, "/questions/") && strings.HasSuffix(r.URL.Path, "/study")) || r.URL.Path == "/review/daily/action" || r.URL.Path == "/automation/action" || r.URL.Path == "/api/learning-actions" || r.URL.Path == "/api/listening-reflections" || r.URL.Path == "/api/knowledge-semantic" {
			r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		}
		if r.URL.Path == "/api/knowledge-rerank" {
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
		}
		if r.URL.Path == "/api/knowledge-search-feedback" {
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
		}
		privateRoutes.ServeHTTP(w, r)
	}))
	return gzipResponses(mux)
}

func (srv *Server) registerStaticRoutes(mux *http.ServeMux) {
	staticFS, err := StaticFS()
	if err != nil {
		panic(err)
	}
	mux.Handle("/static/", http.StripPrefix("/static/", staticAssets(http.FS(staticFS))))
}

func (srv *Server) registerPublicRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/manifest.webmanifest", srv.handleWebManifest)
	mux.HandleFunc("/offline", srv.handleOfflineShell)
	mux.HandleFunc("/sw.js", srv.handleOfflineWorker)
	mux.Handle("/login", auth.CSRFProtect(http.HandlerFunc(srv.handleLogin)))
	mux.Handle("/register", auth.CSRFProtect(http.HandlerFunc(srv.handleRegister)))
	mux.Handle("/logout", auth.CSRFProtect(http.HandlerFunc(srv.handleLogout)))
}

func (srv *Server) protectedRoutes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
	})
	mux.HandleFunc("/dashboard", srv.handleDashboard)
	mux.HandleFunc("/api/learning-actions", srv.handleLearningActions)
	mux.HandleFunc("/api/knowledge-semantic", srv.handleKnowledgeSemantic)
	mux.HandleFunc("/api/listening-reflections", srv.handleListeningReflections)
	mux.HandleFunc("/listening-reflections", srv.handleListeningReflectionPage)
	mux.HandleFunc("/listening-reflections/", srv.handleListeningReflectionPage)
	mux.HandleFunc("/voice-notes", srv.handleVoiceNotes)
	mux.HandleFunc("/voice-notes/price", srv.handleVoicePrice)
	mux.HandleFunc("/api/voice-notes/upload", srv.handleVoiceUpload)
	mux.HandleFunc("/api/voice-notes/session", srv.handleVoiceSession)
	mux.HandleFunc("/api/voice-notes/", srv.handleVoiceDraft)
	mux.HandleFunc("/questions", srv.handleLearningQuestions)
	mux.HandleFunc("/questions/action", srv.handleLearningQuestionAction)
	srv.registerUnderstandingRoutes(mux)
	mux.HandleFunc("/questions/", srv.handleLearningQuestionDetail)
	mux.HandleFunc("GET /questions/{id}/compare", srv.handleQuestionCompare)
	mux.HandleFunc("GET /speakers", srv.handleSpeakers)
	mux.HandleFunc("GET /speakers/{$}", srv.handleSpeakers)
	mux.HandleFunc("GET /speakers/{name}", srv.handleSpeakerTimeline)
	mux.HandleFunc("/api/learning-excerpts", srv.handleLearningExcerpts)
	mux.HandleFunc("/snips", srv.handleSnips)
	mux.HandleFunc("/snips/action", srv.handleSnipAction)
	mux.HandleFunc("/review/enroll", srv.handleReviewEnroll)
	mux.HandleFunc("/api/podcasts/discover", srv.handlePodcastDiscover)
	mux.HandleFunc("/api/speaker-mapping", srv.handleSpeakerMapping)
	mux.HandleFunc("/ask", srv.handleAskLibrary)
	mux.HandleFunc("/api/offline/", srv.handleOfflineLearning)
	mux.HandleFunc("/quality-cases", srv.handleArticleQualityCases)
	mux.HandleFunc("/quality-cases/action", srv.handleArticleQualityAction)
	srv.registerLearningExportRoutes(mux)
	mux.HandleFunc("/knowledge-articles", srv.handleKnowledgeArticles)
	mux.HandleFunc("/knowledge-updates", srv.handleKnowledgeUpdates)
	mux.HandleFunc("/knowledge-updates/action", srv.handleKnowledgeUpdateAction)
	mux.HandleFunc("/knowledge-updates/", srv.handleKnowledgeUpdateDetail)
	mux.HandleFunc("/knowledge-articles/candidate", srv.handleKnowledgeCandidate)
	mux.HandleFunc("/knowledge-articles/generate", srv.handleKnowledgeArticleGenerate)
	mux.HandleFunc("/knowledge-articles/settings", srv.handleKnowledgeArticleSettings)
	mux.HandleFunc("/knowledge-articles/action", srv.handleKnowledgeArticleAction)
	mux.HandleFunc("/knowledge-articles/retry", srv.handleKnowledgeArticleRetry)
	mux.HandleFunc("/knowledge-articles/", srv.handleKnowledgeArticleDetail)
	mux.HandleFunc("/workbench", srv.handleWorkbench)
	mux.HandleFunc("/attention", srv.handleAttentionQueue)
	mux.HandleFunc("/themes", srv.handleThemes)
	mux.HandleFunc("/themes/create", srv.handleThemeCreate)
	mux.HandleFunc("/themes/status", srv.handleThemeStatus)
	mux.HandleFunc("/themes/keypoints", srv.handleThemeKeyPoint)
	mux.HandleFunc("/themes/scout", srv.handleScoutRun)
	mux.HandleFunc("/workbench/profiles", srv.handleEditorialProfileCreate)
	mux.HandleFunc("/workbench/discovery-settings", srv.handleDiscoverySettings)
	mux.HandleFunc("/workbench/creation-proposals/accept", srv.handleCreationProposalAccept)
	mux.HandleFunc("/workbench/creation-history", srv.handleCreationHistoryCreate)
	mux.HandleFunc("/workbench/ideation", srv.handleIdeationSessionCreate)
	mux.HandleFunc("/workbench/research-needs", srv.handleResearchNeedCreate)
	mux.HandleFunc("/workbench/research-needs/resolve", srv.handleResearchNeedResolve)
	mux.HandleFunc("/workbench/creation-briefs/confirm", srv.handleCreationBriefConfirm)
	mux.HandleFunc("/workbench/creation-briefs/write", srv.handleCreationBriefWrite)
	mux.HandleFunc("/workbench/creation-briefs/edit", srv.handleCreationBriefEdit)
	mux.HandleFunc("/workbench/model-prices", srv.handleModelPrice)
	mux.HandleFunc("/workbench/proposals", srv.handleArticleProposalCreate)
	mux.HandleFunc("/workbench/proposals/status", srv.handleArticleProposalStatus)
	mux.HandleFunc("/workbench/curate", srv.handleCuratorRun)
	mux.HandleFunc("/workbench/briefs", srv.handleArticleBriefCreate)
	mux.HandleFunc("/workbench/briefs/confirm", srv.handleArticleBriefConfirm)
	mux.HandleFunc("/workbench/drafts", srv.handleArticleDraftCreate)
	mux.HandleFunc("/workbench/drafts/", srv.handleArticleDraftDetail)
	mux.HandleFunc("/workbench/revisions", srv.handleArticleRevisionCreate)
	mux.HandleFunc("/workbench/revisions/", srv.handlePublicationPackage)
	mux.HandleFunc("/workbench/reviews/evidence", srv.handleEvidenceReviewRun)
	mux.HandleFunc("/workbench/reviews/style", srv.handleStyleReviewRun)
	mux.HandleFunc("/workbench/reviews/claims", srv.handleClaimReviewRun) // R20：独立主张审校入队
	mux.HandleFunc("/workbench/write", srv.handleArticleWriterRun)
	mux.HandleFunc("/workbench/revise", srv.handleArticleRevisionWriterRun)
	mux.HandleFunc("/automation", srv.handleAutomation)
	mux.HandleFunc("/api/automation", srv.handleAutomation)
	mux.HandleFunc("/automation/action", srv.handleAutomationAction)
	mux.HandleFunc("/automation/", srv.handleAutomationDetail)
	mux.HandleFunc("/progress", srv.handleProgress)
	mux.HandleFunc("/api/progress", srv.handleProgressAPI)
	mux.HandleFunc("/podcasts", srv.handlePodcasts)
	mux.HandleFunc("/podcasts/new", srv.handlePodcastNew)
	mux.HandleFunc("/api/podcasts/ingestion-policy", srv.handlePodcastIngestionPolicy)
	mux.HandleFunc("/podcasts/", srv.handlePodcastDetail)
	mux.HandleFunc("/uploads", srv.handleUploads)
	mux.HandleFunc("/uploads/new", srv.handleUploadNew)
	mux.HandleFunc("/uploads/link", srv.handleUploadLink)
	mux.HandleFunc("/documents", srv.handleDocuments)
	mux.HandleFunc("/documents/new", srv.handleDocumentNew)
	mux.HandleFunc("/documents/import", srv.handleDocumentImport)
	mux.HandleFunc("/documents/pdf", srv.handleDocumentPDF)
	mux.HandleFunc("/documents/keypoints", srv.handleDocumentKeyPoint)
	mux.HandleFunc("/documents/version", srv.handleDocumentVersion)
	mux.HandleFunc("/documents/", srv.handleDocumentDetail)
	mux.HandleFunc("/sources/", srv.handleSourceDetail) // /sources/{type}/{id}[/dj|/download|/versions|/translation|/mindmap]
	mux.HandleFunc("/review/daily", srv.handleDailyReview)
	mux.HandleFunc("/review/daily/action", srv.handleDailyReviewAction)
	mux.HandleFunc("/review", srv.handleLearningReview)
	mux.HandleFunc("/review/action", srv.handleLearningReviewAction)
	mux.HandleFunc("GET /review/weekly-export", srv.handleWeeklyExport)
	mux.HandleFunc("POST /review/weekly-export/sync", srv.handleWeeklyExportSync)
	mux.HandleFunc("/notes", srv.handleNotes)
	mux.HandleFunc("/search", srv.handleSearch)
	mux.HandleFunc("/api/knowledge-rerank", srv.handleKnowledgeRerank)
	mux.HandleFunc("/api/knowledge-search-feedback", srv.handleKnowledgeSearchFeedback)
	mux.HandleFunc("/search/settings", srv.handleKnowledgeSearchSettings)
	mux.HandleFunc("/api/knowledge-search-settings", srv.handleKnowledgeSearchSettings)
	mux.HandleFunc("/keypoints", srv.handleKeyPoints)
	mux.HandleFunc("/graph", srv.handleGraph)
	mux.HandleFunc("/api/graph", srv.handleGraphAPI)
	mux.HandleFunc("/api/keypoints/search", srv.handleKeyPointsSearch)
	mux.HandleFunc("/api/keypoints/status", srv.handleKeyPointStatus)
	mux.HandleFunc("/api/keypoints/quality", srv.handleKeyPointQuality)
	mux.HandleFunc("/api/keypoints/batch-status", srv.handleKeyPointBatchStatus)
	mux.HandleFunc("/api/annotation", srv.handleAnnotation)
	mux.HandleFunc("/api/pin", srv.handlePin)
	mux.HandleFunc("/api/collection", srv.handleCollection)
	mux.HandleFunc("/api/collection/item", srv.handleCollectionItem)
	mux.HandleFunc("/settings", srv.handleSettings)
	mux.HandleFunc("/settings/models", srv.handleSettingsModels)
	mux.HandleFunc("/api/qa", srv.handleEvidenceQA)                       // 向后兼容别名
	mux.HandleFunc("/api/evidence-qa", srv.handleEvidenceQA)              // 规范路径（ADR-0018）
	mux.HandleFunc("/api/paraphrase", srv.handleParaphrase)               // Paraphrase（GeneratedDerivative，ADR-0018 R2）
	mux.HandleFunc("/api/study-chat", srv.handleStudyChat)                // StudyChat（GeneratedDerivative，ADR-0018 R3）
	mux.HandleFunc("/api/study-chat/history", srv.handleStudyChatHistory) // StudyChat 历史回看
	mux.HandleFunc("/api/study-chat/status", srv.handleLegacyStudyStatus)
	mux.HandleFunc("/api/study-chat/retry", srv.handleLegacyStudyRetry)
	mux.HandleFunc("/api/process", srv.handleProcess)
	mux.HandleFunc("/api/source-progress", srv.handleSourceProgressAPI) // 单集处理进度轮询（只读）
	mux.HandleFunc("/api/source-policy", srv.handleSourcePolicy)
	mux.HandleFunc("/evidence/", srv.handleFrozenEvidence)
	mux.HandleFunc("/notes/", srv.handleNoteHistory)
	mux.HandleFunc("/api/owner-notes", srv.handleOwnerNote)
	mux.HandleFunc("/api/material-candidates", srv.handleMaterialCandidateCreate)
	mux.HandleFunc("/api/material-candidates/decision", srv.handleMaterialCandidateDecision)
	mux.HandleFunc("/api/material-candidates/promote", srv.handleMaterialCandidatePromote)
	mux.HandleFunc("/api/rights-constraints", srv.handleRightsConstraint)
	mux.HandleFunc("/api/purge", srv.handlePurge) // Purge（ADR-0012）：完整删除 Source
	mux.HandleFunc("/api/process-batch", srv.handleProcessBatch)
	mux.HandleFunc("/api/audio/", srv.handleAudio)
	mux.HandleFunc("/api/narration/", srv.handleNarration)                 // Narration 解说音轨（ADR-0019）
	mux.HandleFunc("/api/clip/", srv.handleHighlightClip)                  // 高光真实音频区间（程序切出，按 sha256 缓存）
	mux.HandleFunc("/practice", srv.handlePracticeQuestions)               // 练习问题（自我检验，跨来源）
	mux.HandleFunc("/api/translation/", srv.handleTranslationAPI)          // 对齐译文（CitedDerivative，程序解析时间）
	mux.HandleFunc("/api/mindmap/", srv.handleMindMapAPI)                  // 结构导图数据（章节/要点，只读）
	mux.HandleFunc("/mindmap/", srv.handleMindMapPage)                     // 结构导图页面
	mux.HandleFunc("/practice/action", srv.handlePracticeAction)           // 生成/记录自评
	mux.HandleFunc("/podcasts/opml", srv.handleOPMLImport)                 // OPML 批量导入订阅
	mux.HandleFunc("/api/listening-progress", srv.handleListeningProgress) // 听播进度（D07）
	mux.HandleFunc("/api/listening-session", srv.handleListeningSession)
	mux.HandleFunc("/api/listening-queue", srv.handleListeningQueue)
	mux.HandleFunc("/listening-queue", srv.handleListeningQueuePage)
	mux.HandleFunc("/creation/selections", srv.handleCreationSelections)                // 创作素材选择（C01）
	mux.HandleFunc("/workbench/ideation/round", srv.handleIdeationRoundCreate)          // C02：追加构思轮次
	mux.HandleFunc("/workbench/ideation/rounds", srv.handleIdeationRoundsDetail)        // C02：轮次详情
	mux.HandleFunc("/workbench/ideation/diagnose", srv.handleIdeationDiagnose)          // C03：入队诊断
	mux.HandleFunc("/workbench/ideation/promote", srv.handleIdeationClaimPromote)       // R13：诊断候选提升为提案
	mux.HandleFunc("/workbench/record-article-history", srv.handleRecordArticleHistory) // C13：登记创作历史
	mux.HandleFunc("/workbench/proposal-decision", srv.handleProposalDecision)          // C06：候选决策
	mux.HandleFunc("/api/source-snapshots/", srv.handleSourceSnapshot)                  // 来源快照只读定位（B01）
	mux.HandleFunc("/api/retry-stage", srv.handleRetryStage)                            // 分阶段精确重试（B09）
	mux.HandleFunc("/digests", srv.handleDigestList)
	mux.HandleFunc("/digest/", srv.handleDigestDetail)                                 // 精读文草稿页（ADR-0023）
	mux.HandleFunc("/digest/search-source/status", srv.handleDigestSearchSourceStatus) // ⑥b 落源确认/剔除
	mux.HandleFunc("/digest/rewrite-retry", srv.handleDigestRewriteRetry)              // 渠道改写重试
	mux.HandleFunc("/api/digest", srv.handleDigestEnqueue)                             // 单集生成精读文（T1）
	mux.HandleFunc("/api/digest/batch", srv.handleDigestBatch)                         // 列表批量（D1 逐集隔离）
	return mux
}
