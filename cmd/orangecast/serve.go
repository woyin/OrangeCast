package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/woyin/orangecast/internal/config"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/queue"
	"github.com/woyin/orangecast/internal/rss"
	"github.com/woyin/orangecast/internal/server"
	"github.com/woyin/orangecast/internal/store"
)

// runServe 启动 HTTP 服务（默认命令）。
func runServe() {
	if err := config.LoadEnvironmentFile(".env"); err != nil {
		log.Fatalf("加载环境配置失败: %v", err)
	}
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("配置错误: %v", err)
	}

	// 统一数据目录（ADR-0010）：DB / evidence / tmp / backups
	if err := cfg.EnsureDirs(); err != nil {
		log.Fatalf("创建数据目录: %v", err)
	}

	// 数据库
	s, err := store.Open(cfg.DBPath)
	if err != nil {
		log.Fatalf("打开数据库: %v", err)
	}
	defer s.Close()

	// provider 选择器 + worker + cron 刷新器
	selector := provider.NewSelector(cfg.GroqAPIKey, cfg.OpenAIAPIKey)
	selector.WithPod(cfg.PodAPIKey, cfg.PodBaseURL, cfg.PodModel)
	selector.WithEmbedding(cfg.EmbeddingAPIKey, cfg.EmbeddingBaseURL, cfg.EmbeddingModel, cfg.EmbeddingDimensions).WithEmbeddingProfile(cfg.EmbeddingProfile)
	selector.WithRerank(cfg.RerankAPIKey, cfg.RerankBaseURL, cfg.RerankModel)
	// 从 SQLite settings 覆盖 key/URL（可页面配置，ADR-0009 扩展）
	if st, err := s.GetSettings(context.Background()); err == nil {
		selector.ApplySettingsFrom(st)
	}
	// Narration 解说音轨：Gemini TTS，独立于 groq/openai；调用预算由 TTSCallsPerSource 控制。
	// 引擎未安装时 Available()==false，worker 跳过合成、不阻塞主流程。
	// D03：语言与单次合成超时来自配置（KOKORO_LANGUAGE / KOKORO_TIMEOUT_SECONDS）。
	selector.WithNarration(provider.NewGeminiTTSProvider(cfg.TTSAPIKey, cfg.TTSModel, cfg.TTSVoice, cfg.TTSStyle).
		WithBaseURL(cfg.TTSBaseURL).
		WithSynthTimeout(time.Duration(cfg.TTSTimeoutSeconds) * time.Second))
	worker := queue.NewWorker(s, selector, cfg.TempDir, cfg.EvidenceDir, cfg.NarrationDir).WithClipDir(cfg.ClipDir).WithNarrationCallBudget(cfg.TTSCallsPerSource).WithNarrationMaxChars(cfg.TTSMaxChars).WithVoice(cfg.VoiceDir, cfg.VoiceASRProvider, cfg.VoiceASRModel, cfg.VoiceASRBaseURL, cfg.VoiceASRAPIKey)
	refresher := rss.NewRefresher(s)
	refresher.Start()
	defer refresher.Stop()

	// SQLite 驱动 worker：启动恢复 + 周期领取（ADR-0006）
	workerCtx, workerCancel := context.WithCancel(context.Background())
	defer workerCancel()

	// HTTP server
	srv, err := server.New(cfg, s, worker, refresher, selector)
	if err != nil {
		log.Fatalf("初始化 server: %v", err)
	}
	go worker.Run(workerCtx)
	go func() {
		if err := queue.RunLearningExportCleanup(workerCtx, s, filepath.Join(cfg.DataDir, "learning-exports")); err != nil && workerCtx.Err() == nil {
			log.Printf("学习成果包清理失败: %v", err)
		}
	}()
	srv.StartAutomaticDiscovery(workerCtx)
	srv.StartKnowledgeArticles(workerCtx)
	srv.StartLearningReviews(workerCtx)
	go reportKnowledgePrewarm(workerCtx, s.PrewarmKnowledgeEmbeddingMatrixReport, log.Printf)
	// 运行期清理：过期会话与登录限流记录（启动即清理一次，之后每小时）。
	go runPeriodicCleanup(workerCtx, runtimeCleanupInterval, func(ctx context.Context) error {
		srv.CleanupLoginLimiter()
		return s.DeleteExpiredSessions(ctx)
	})

	httpServer := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           srv.Router(),
		ReadTimeout:       15 * time.Minute, // 上传大文件需要
		WriteTimeout:      15 * time.Minute,
		ReadHeaderTimeout: 10 * time.Second, // 限制慢速请求头，防慢速攻击
		IdleTimeout:       2 * time.Minute,  // 复用连接的空闲上限
	}

	// 优雅关闭
	go func() {
		log.Printf("OrangeCast 启动于 :%s", cfg.Port)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("服务器错误: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("正在关闭…")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	workerCancel()
	if err := httpServer.Shutdown(ctx); err != nil {
		log.Printf("HTTP 服务关闭失败: %v", err)
	}
}

// prewarmKnowledge 抽象启动期语义索引预热调用，便于测试预热账目分支。
type prewarmKnowledge func(context.Context) (*store.EmbeddingPrewarmReport, error)

// reportKnowledgePrewarm 记录启动期语义索引预热结局：取消、失败、无已授权索引、
// 质量门禁跳过与成功。跳过只写各自原因，不与成功混淆。
func reportKnowledgePrewarm(ctx context.Context, prewarm prewarmKnowledge, logf func(string, ...any)) {
	report, err := prewarm(ctx)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		logf("语义索引预热跳过: %v", err)
		return
	}
	if report == nil {
		return
	}
	if report.Skipped != "" {
		logf("语义索引预热跳过: %s", report.Skipped)
		return
	}
	// 预热只改善首次检索的 warm 路径，冷加载延迟仍需单独测量。
	logf("语义索引预热完成: 窗口=%d 对象=%d 编码=%s 用时=%s", report.Windows, report.Objects, report.Encoding, report.Duration.Round(time.Millisecond))
}

// runtimeCleanupInterval 运行期清理周期：过期会话与登录限流记录。
const runtimeCleanupInterval = time.Hour

// runPeriodicCleanup 立即执行一次清理，之后按 interval 周期执行；ctx 取消后退出。
// 单次清理失败只记日志，不终止服务。
func runPeriodicCleanup(ctx context.Context, interval time.Duration, cleanup func(context.Context) error) {
	cleanupOnce := func() {
		if err := cleanup(ctx); err != nil {
			log.Printf("运行期清理失败: %v", err)
		}
	}
	cleanupOnce()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cleanupOnce()
		}
	}
}
