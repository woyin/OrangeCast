// Package queue 实现 SQLite 驱动的可恢复处理队列（ADR-0006）。
//
// worker.go 是核心：启动时回收 running 任务、周期领取 queued 任务、租约 + 心跳续约，
// 失败/中断后可重新领取（至少一次执行）。流水线：doTranscribe（证据持久化 + 转录）→
// doAnalyze（知识卡片 + KeyPoint 索引 + 高光 + Narration）。audio.go 提供码率选择、
// 时长探测与 ffmpeg 转码工具。
package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/woyin/orangecast/internal/filehash"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/safehttp"
	"github.com/woyin/orangecast/internal/store"
)

const (
	leaseDuration  = "60 seconds" // SQLite datetime modifier
	heartbeatEvery = 20 * time.Second
	pollInterval   = 3 * time.Second
	maxAudioSize   = 500 << 20 // 单集音频最大下载量（500MB）
	// Groq 的 25MB 上限包含 multipart 开销；EvidenceAudio 留出余量，避免边界 413。
	// R03：额度不足任务的延迟租约——到期后重新领取再尝试准入，不阻塞其他任务。
	dailyLimitDeferLease = "10 minutes"
)

// Worker 处理转录与分析任务。
// SQLite 驱动（ADR-0006）：启动时回收 running 任务，周期领取 queued 任务，
// 领取时设置租约，处理中心跳续约；失败/中断后任务可被重新领取（至少一次执行）。
type Worker struct {
	store        *store.Store
	selector     *provider.Selector
	tempDir      string
	evidenceDir  string
	narrationDir string
	// narrationCallBudget 是每个来源允许的真实 TTS 调用次数（默认 1）。
	// 云端 TTS 按次数计费并受供应商配额限制，超出预算的段落不再合成。
	narrationCallBudget int
	// narrationMaxChars 是单次请求的字符预算：超出按句末截断，绝不拆成第二次请求。
	narrationMaxChars int
	clipDir           string
	voiceDir          string
	voiceSelector     *provider.Selector
	client            *http.Client
	poll              time.Duration
	// bundleFor 选择本次任务的 provider bundle（ADR-0009 默认 Groq；测试可注入 fake）。
	bundleFor func(*models.ProcessingJob) (*provider.ProviderBundle, error)
	// rawAudioFor optionally substitutes the external media fetch boundary. The
	// production default remains fetchRawAudio with safehttp validation.
	rawAudioFor func(context.Context, *models.ProcessingJob) (string, func(), error)
	// taskConfigFor 解析任务的 Provider/Model 配置（B04 预算检查使用）。
	taskConfigFor func(*models.ProcessingJob) (provider.TaskConfig, error)
	// localExport applies the export result with its own transactional control recheck.
	localExport func(context.Context, *models.ProcessingJob) error
	// onProcessed 在来源完成知识卡片并标记 processed 后调用（通知等旁路）；必须自行保证不阻塞、不 panic。
	onProcessed func(ctx context.Context, sourceType models.SourceType, sourceID, title, summary string)
}

// WithNarrationMaxChars 设置单次 TTS 请求的字符预算（n<=0 时回落到 600）。
// 预算决定"能说多久"：600 字约 2 分钟（实测约 4.5 字/秒）。
func (w *Worker) WithNarrationMaxChars(n int) *Worker {
	if n <= 0 {
		n = 600
	}
	w.narrationMaxChars = n
	return w
}

// WithNarrationCallBudget 设置每个来源允许的真实 TTS 调用次数（n<=0 时回落到 1）。
// 云端 TTS 按次计费，默认 1 次/来源：超出的解说段落保持未合成，结果里会记录原因。
func (w *Worker) WithNarrationCallBudget(n int) *Worker {
	if n <= 0 {
		n = 1
	}
	w.narrationCallBudget = n
	return w
}

// WithClipDir sets where derived highlight clips live (default DATA_DIR/clips).
// Clips are rebuildable from EvidenceAudio, so they are never part of backups.
func (w *Worker) WithClipDir(dir string) *Worker {
	if dir != "" {
		w.clipDir = dir
	}
	return w
}

// WithLearningExporter installs the local bundle assembler; it cannot enable model calls.
func (w *Worker) WithLearningExporter(assemble func(context.Context, *models.ProcessingJob) error) *Worker {
	w.localExport = assemble
	return w
}

// WithOnProcessed 注册来源处理完成后的回调（推送通知等）。回调失败不得影响流水线。
func (w *Worker) WithOnProcessed(fn func(ctx context.Context, sourceType models.SourceType, sourceID, title, summary string)) *Worker {
	w.onProcessed = fn
	return w
}

// NewWorker 构造一个 worker。tempDir 存放下载数据与转码中间产物；evidenceDir 持久保存
// 标准化 EvidenceAudio；narrationDir 保存 Highlight 的 TTS 解说音轨（独立于 evidence，不进备份）。
// HTTP 客户端复用 SSRF 防护（safehttp）：逐跳重定向校验 + 私网拦截 + 体积上限。
// bundleFor 默认读 SQLite settings 按任务类型选择 Provider/Model，读失败时降级到 Groq 默认。
func NewWorker(s *store.Store, sel *provider.Selector, tempDir, evidenceDir, narrationDir string) *Worker {
	client := safehttp.NewClient(10, maxAudioSize, 15*time.Minute)
	w := &Worker{
		store: s, selector: sel, tempDir: tempDir, evidenceDir: evidenceDir, narrationDir: narrationDir,
		clipDir:             filepath.Join(evidenceDir, "..", "clips"),
		narrationCallBudget: 1,
		narrationMaxChars:   600,
		client:              client, poll: pollInterval,
	}
	w.taskConfigFor = func(job *models.ProcessingJob) (provider.TaskConfig, error) {
		// R04：优先读取入队时冻结的任务配置；空（旧任务）走当前设置兼容路径，
		// 不伪造它从未保存的历史配置。
		if exec, err := w.store.GetJobExecution(context.Background(), job.ID); err == nil && exec.ConfiguredProvider != "" {
			return provider.TaskConfig{Provider: exec.ConfiguredProvider, Model: exec.ConfiguredModel}, nil
		}
		// 读 settings 选每任务的 Provider + Model（ADR-0009 扩展；旧任务兼容路径）
		st, err := w.store.GetSettings(context.Background())
		if err != nil {
			return provider.TaskConfig{}, err
		}
		var tc provider.TaskConfig
		switch job.JobType {
		case models.JobTranscribe:
			tc = provider.TaskConfig{Provider: ptrStr(st.TranscriptionProvider), Model: ptrStr(st.TranscriptionModel)}
		case models.JobAnalyze:
			// analyze job 包含分析+高光，用 analysis 配置
			tc = provider.TaskConfig{Provider: ptrStr(st.AnalysisProvider), Model: ptrStr(st.AnalysisModel)}
		case models.JobDigest:
			// 精读文写作复用 Writer 角色配置（ADR-0023：与文章写作同池计费治理）
			tc = provider.TaskConfig{Provider: ptrStr(st.WriterProvider), Model: ptrStr(st.WriterModel)}
		case models.JobHighlight:
			// 高光独立任务（B06）使用高光角色配置
			tc = provider.TaskConfig{Provider: ptrStr(st.HighlightProvider), Model: ptrStr(st.HighlightModel)}
		case models.JobNarration:
			// 解说任务（B07）：本地 TTS 零成本，Provider 路由保持默认
			tc = provider.TaskConfig{Provider: ptrStr(st.HighlightProvider), Model: ptrStr(st.HighlightModel)}
		case models.JobKeypointQuality:
			// 重点质量判定（K02）使用分析角色配置（判定与生成分开提示词）
			tc = provider.TaskConfig{Provider: ptrStr(st.AnalysisProvider), Model: ptrStr(st.AnalysisModel)}
		case models.JobDigestRewrite:
			// 渠道改写（G06）复用 Writer 角色配置（与文章同池计费）
			tc = provider.TaskConfig{Provider: ptrStr(st.WriterProvider), Model: ptrStr(st.WriterModel)}
		case models.JobCuratorBrief:
			tc = provider.TaskConfig{Provider: ptrStr(st.CuratorProvider), Model: ptrStr(st.CuratorModel)}
		case models.JobClaimWriting, models.JobClaimRevision:
			// claim-aware 写作与 AI 修订（R21）同池计费治理。
			tc = provider.TaskConfig{Provider: ptrStr(st.WriterProvider), Model: ptrStr(st.WriterModel)}
		case models.JobClaimReview:
			// 独立主张审校（R20）与重点质量同池：判定用 analysis 角色配置。
			tc = provider.TaskConfig{Provider: ptrStr(st.AnalysisProvider), Model: ptrStr(st.AnalysisModel)}
		case models.JobStyleReview:
			// 独立风格审校（R20）使用 StyleEditor 角色配置。
			tc = provider.TaskConfig{Provider: ptrStr(st.StyleEditorProvider), Model: ptrStr(st.StyleEditorModel)}
		case models.JobPracticeReview:
			// 练习问题生成（K02）是判定型文本任务，复用分析角色配置。
			tc = provider.TaskConfig{Provider: ptrStr(st.AnalysisProvider), Model: ptrStr(st.AnalysisModel)}
		case models.JobTranslate:
			// 对齐翻译（Translation）同样属文本分析任务，复用分析角色配置。
			tc = provider.TaskConfig{Provider: ptrStr(st.AnalysisProvider), Model: ptrStr(st.AnalysisModel)}
		default:
			tc = provider.TaskConfig{Provider: "groq"}
		}
		if tc.Provider == "" {
			tc.Provider = "groq"
		}
		return tc, nil
	}
	w.bundleFor = func(job *models.ProcessingJob) (*provider.ProviderBundle, error) {
		tc, err := w.taskConfigFor(job)
		if err != nil {
			return nil, err
		}
		if job.SourceType == "voice_note" {
			ex, e := w.store.GetJobExecution(context.Background(), job.ID)
			if e != nil {
				return nil, e
			}
			var in store.VoiceASRInput
			if e = json.Unmarshal([]byte(ex.InputSnapshotJSON), &in); e != nil {
				return nil, e
			}
			if in.Connection == "voice" {
				if w.voiceSelector == nil {
					return nil, fmt.Errorf("冻结的独立语音连接已移除，不能切换端点")
				}
				if in.ConnectionID != "" && in.ConnectionID != w.voiceSelector.TranscriptionConnectionID(tc.Provider) {
					return nil, fmt.Errorf("冻结的语音端点已改变，请显式确认新转写任务")
				}
				tc.Transcription = true
				return w.voiceSelector.BundleForTask(tc)
			}
			if in.ConnectionID != "" && in.ConnectionID != w.selector.TranscriptionConnectionID(tc.Provider) {
				return nil, fmt.Errorf("冻结的转录端点已改变，请显式确认新转写任务")
			}
		}
		tc.Transcription = job.JobType == models.JobTranscribe
		return w.selector.BundleForTask(tc)
	}
	return w
}

// WithBundleResolver replaces provider selection for this worker. It is useful
// for deterministic local deployments and end-to-end tests that keep the real
// queue/worker path while substituting external model and media providers. Call
// it during assembly, before the worker starts processing jobs.
func (w *Worker) WithBundleResolver(resolve func(*models.ProcessingJob) (*provider.ProviderBundle, error)) *Worker {
	if resolve != nil {
		w.bundleFor = resolve
	}
	return w
}

// WithRawAudioResolver replaces only the external media acquisition boundary.
// The resolver returns a readable local path and a cleanup function. Call it
// during assembly; production code should normally use the safehttp default.
func (w *Worker) WithRawAudioResolver(resolve func(context.Context, *models.ProcessingJob) (string, func(), error)) *Worker {
	w.rawAudioFor = resolve
	return w
}

// Run 启动 SQLite 驱动工作循环。
// 1) 启动恢复：所有 running 任务置回 queued（旧进程已死，至少一次执行）。
// 2) 周期领取并处理任务；无任务时等待下一个周期。
// 阻塞直到 ctx 取消。
func (w *Worker) Run(ctx context.Context) {
	if err := w.store.ResetRunningOnStartup(ctx); err != nil {
		log.Printf("启动恢复 running 任务失败: %v", err)
	}
	if err := w.CleanupVoiceFiles(ctx); err != nil {
		log.Printf("清理语音草稿失败: %v", err)
	}
	if err := w.store.ExpireListeningReflections(ctx, time.Now()); err != nil {
		log.Printf("清理听后整理草稿失败: %v", err)
	}
	// 恢复中断的 Purge（文件删除 + DB 删除，ADR-0012）
	if err := w.ResumePurges(ctx); err != nil {
		log.Printf("启动恢复 Purge 失败: %v", err)
	}
	cleanupTicker := time.NewTicker(time.Hour)
	defer cleanupTicker.Stop()
	ticker := time.NewTicker(w.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-cleanupTicker.C:
			if err := w.store.ExpireListeningReflections(ctx, time.Now()); err != nil {
				log.Printf("清理听后整理草稿失败: %v", err)
			}
			if err := w.CleanupVoiceFiles(ctx); err != nil {
				log.Printf("清理语音草稿失败: %v", err)
			}
		case <-ticker.C:
			if err := w.ScheduleKnowledgeEmbeddings(ctx); err != nil {
				log.Printf("语义索引增量准入失败: %v", err)
			}
			if err := w.ProcessOne(ctx); err != nil {
				log.Printf("worker 周期处理错误: %v", err)
			}
		}
	}
}

// ProcessOne 领取并同步处理一个任务（可测试）。无任务时返回 nil。
func (w *Worker) ProcessOne(ctx context.Context) error {
	job, err := w.store.ClaimNextJob(ctx, leaseDuration)
	if err != nil {
		return fmt.Errorf("领取任务: %w", err)
	}
	if job == nil {
		return nil
	}
	return w.processClaimed(ctx, job)
}

// processClaimed 处理已领取的任务：心跳续约 + 执行 + 终态。
func (w *Worker) processClaimed(ctx context.Context, job *models.ProcessingJob) error {
	// B02/R02-b：结果已持久化的任务（进程在结果落库后、终态写入前中断）恢复时按
	// 持久结果状态处置，不盲目重执行：
	//   - complete：直接复用，不重放远端调用，同步结算预占；
	//   - unknown：远端可能已执行但本地无可用结果——阻断自动重执行并可见，
	//     预占保留待处理；复用 pending 预占不构成重新调用模型的授权。
	if exec, err := w.store.GetJobExecution(ctx, job.ID); err == nil {
		switch exec.ResultState {
		case models.JobResultComplete:
			log.Printf("任务 %s 命中已持久化结果，恢复时直接复用", job.ID)
			w.settleJobBudget(ctx, job)
			return w.store.MarkJobSucceeded(ctx, job.ID)
		case models.JobResultUnknown:
			log.Printf("任务 %s 结果未知，阻断自动重执行（需人工确认）", job.ID)
			w.finalizeJobBudgetOnFailure(ctx, job)
			if job.JobType == models.JobKnowledgeArticle {
				_ = w.store.FailKnowledgeArticleRun(ctx, job.ID, "远端结果未知，请显式重试")
			}
			if job.JobType == models.JobQuestionStudy {
				if job.SourceType == "study_chat" {
					_ = w.store.FailLegacyStudy(ctx, job.ID)
				} else {
					_ = w.store.FailQuestionStudyGeneration(ctx, job.ID)
				}
			}
			if job.JobType == models.JobWeeklyReview {
				_ = w.store.FailLearningReview(ctx, job.SourceID, "远端结果未知，请显式重试")
			}
			if job.SourceType == "voice_note" {
				_ = w.store.FailVoiceASR(ctx, job.SourceID, job.ID, "远端结果未知，请显式重试")
			}
			return w.store.MarkJobFailed(ctx, job.ID, "远端结果未知（result_state=unknown），已阻止自动重执行；请人工确认后重新入队")
		}
	}
	hbCtx, hbCancel := context.WithCancel(ctx)
	defer hbCancel()
	go w.heartbeatLoop(hbCtx, job.ID)

	if err := w.processJob(hbCtx, job); err != nil {
		// R03：日限额额度不足是暂时状态——延迟租约后由现有调度规则重试准入，
		// 不标记失败、不把来源标记失败，也不把后续任务阻塞在队列头部。
		if errors.Is(err, store.ErrAutoDailyLimitReached) {
			log.Printf("任务 %s 今日自动处理额度已满，延迟重试: %v", job.ID, err)
			_ = w.store.DeferJobForDailyLimit(ctx, job.ID, dailyLimitDeferLease, err.Error())
			return nil
		}
		// 应用正常关闭会取消 worker context。此时保留 running 状态，
		// 让下一次启动的 ResetRunningOnStartup 将任务重新入队；不能把
		// 可恢复的中断伪装成业务失败。
		if errors.Is(err, context.Canceled) || errors.Is(hbCtx.Err(), context.Canceled) {
			log.Printf("任务 %s 因正常关闭中断，等待下次启动恢复", job.ID)
			return nil
		}
		log.Printf("任务 %s 处理失败: %v", job.ID, err)
		_ = w.store.MarkJobFailed(ctx, job.ID, err.Error())
		if job.JobType == models.JobKnowledgeArticle {
			_ = w.store.FailKnowledgeArticleRun(ctx, job.ID, err.Error())
		}
		if job.JobType == models.JobWeeklyReview {
			_ = w.store.FailLearningReview(ctx, job.SourceID, err.Error())
		}
		if job.SourceType == "voice_note" {
			_ = w.store.FailVoiceASR(ctx, job.SourceID, job.ID, err.Error())
		}
		w.markSourceFailed(ctx, job)
		w.finalizeJobBudgetOnFailure(ctx, job) // B02/B04：按结果已知性收尾预占
		return nil                             // 已标记失败，不算周期错误
	}
	w.settleJobBudget(ctx, job) // B04：成功后以实际费用结算预占
	return w.store.MarkJobSucceeded(ctx, job.ID)
}

// sendPolicyJobTypes 需要在执行时动态检查来源访问策略的任务
// （向 Provider 发送来源内容的任务；本地组装/合成类任务不在此列）。
// 注意 JobClaimWriting/JobClaimReview/JobStyleReview/JobClaimRevision 不在此列：
// 其 job.SourceID 是 draft 身份而非单一来源，逐冻结材料的策略检查在各自 do 内
// 完成（R19/R20/R21）。
var sendPolicyJobTypes = map[models.JobType]bool{
	models.JobTranscribe: true, models.JobAnalyze: true, models.JobDigest: true,
	models.JobHighlight: true, models.JobKeypointQuality: true, models.JobDigestRewrite: true,
	models.JobPracticeReview:    true,
	models.JobTranslate:         true,
	models.JobIdeationDiagnosis: true,
}

// enforceSourceSendPolicy 执行时动态应用来源模型数据策略（R04）：
// LocalOnly 或未批准 Provider 阻止外发；无策略记录的来源类型放行。
func (w *Worker) enforceSourceSendPolicy(ctx context.Context, job *models.ProcessingJob) error {
	if job.SourceType == "voice_note" || !sendPolicyJobTypes[job.JobType] {
		return nil
	}
	tc, err := w.taskConfigFor(job)
	if err != nil {
		return err
	}
	allowed, err := w.store.CanSendSourceToProvider(ctx, job.SourceType, job.SourceID, tc.Provider)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	if !allowed {
		return fmt.Errorf("来源访问策略禁止发送至 %s（LocalOnly 或未批准 Provider）；请 Owner 调整策略后重新入队", tc.Provider)
	}
	return nil
}

// budgetEstimateUnits 返回预算预估计量单位（B04）。转录按音频计费、单位未知，
// 预估 0（价格缺失时由配置缺口路径显式阻塞）；chat 类操作用保守默认值。
func budgetEstimateUnits(operation string) (int, int) {
	switch operation {
	case "analyze":
		return 100_000, 20_000
	case "episode_digest":
		return 120_000, 30_000
	case "highlight":
		return 60_000, 10_000
	case "keypoint_quality":
		return 40_000, 8_000
	case "claim_review":
		return 50_000, 10_000
	case "style_review":
		// 风格审校只发送文章正文与画像约束，输入小于主张审校。
		return 40_000, 8_000
	case "curator_brief":
		return 60_000, 15_000
	case "knowledge_article", "weekly_review":
		return 30_000, 8192
	case "claim_writing", "claim_revision":
		return 100_000, 30_000
	case "digest_rewrite":
		return 30_000, 6_000
	case "practice_review":
		return 60_000, 8_000
	case "translate":
		return 80_000, 20_000
	default:
		return 0, 0
	}
}

// holdJobBudget 调用前预算预占（B04）。非付费任务类型直接放行。
func (w *Worker) holdJobBudget(ctx context.Context, job *models.ProcessingJob) error {
	switch job.JobType {
	case models.JobTranscribe, models.JobAnalyze, models.JobDigest, models.JobHighlight, models.JobKeypointQuality, models.JobDigestRewrite, models.JobIdeationDiagnosis, models.JobClaimReview, models.JobStyleReview, models.JobCuratorBrief, models.JobClaimWriting, models.JobClaimRevision, models.JobKnowledgeArticle, models.JobWeeklyReview, models.JobPracticeReview, models.JobTranslate:
	default:
		return nil
	}
	tc, err := w.taskConfigFor(job)
	if err != nil {
		return err
	}
	if job.SourceType == "voice_note" {
		ex, e := w.store.GetJobExecution(ctx, job.ID)
		if e != nil {
			return e
		}
		var in store.VoiceASRInput
		if e = json.Unmarshal([]byte(ex.InputSnapshotJSON), &in); e != nil {
			return e
		}
		_, e = w.store.HoldVoiceASRBudget(ctx, job.ID, in)
		return e
	}
	if job.JobType == models.JobTranscribe {
		if job.Automated {
			if e := w.store.AdmitAutomatedDailyIntent(ctx, job.ID); e != nil {
				return e
			}
		}
		// Check a configured budget's audio-price gap before downloading any media.
		budget, e := w.store.GetOwnerMonthlyBudget(ctx)
		if e != nil {
			return e
		}
		if budget != nil {
			var prices int
			e = w.store.DB.QueryRowContext(ctx, `SELECT count(*) FROM asr_audio_prices WHERE provider=? AND model=?`, tc.Provider, provider.EffectiveModel(tc.Provider, tc.Model, "transcribe")).Scan(&prices)
			if e != nil {
				return e
			}
			if prices == 0 {
				return fmt.Errorf("预算检查拒绝任务: %w: 音频每分钟价格未登记", store.ErrBudgetUnpriced)
			}
		}
		path, e := w.ensureEvidence(ctx, job)
		if e != nil {
			return e
		}
		duration, e := audioDuration(path)
		if e != nil {
			return e
		}
		hash, e := filehash.SHA256(path)
		if e != nil {
			return e
		}
		in, e := w.store.FreezeSourceASREstimate(ctx, job.ID, tc.Provider, provider.EffectiveModel(tc.Provider, tc.Model, "transcribe"), hash, duration)
		if e != nil {
			return e
		}
		_, e = w.store.HoldSourceASRBudget(ctx, job.ID, in)
		return e
	}
	// 预算针对将要实际调用的生效模型（配置为空时用 Provider 官方默认）。
	model := provider.EffectiveModel(tc.Provider, tc.Model, string(job.JobType))
	if job.JobType == models.JobKnowledgeArticle || job.JobType == models.JobWeeklyReview {
		exec, err := w.store.GetJobExecution(ctx, job.ID)
		if err != nil {
			return err
		}
		var snapshot struct {
			Request provider.KnowledgeArticleRequest `json:"request"`
		}
		if err := json.Unmarshal([]byte(exec.InputSnapshotJSON), &snapshot); err != nil {
			return err
		}
		if exec.ConfigVersion == provider.KnowledgeArticlePromptVersion || exec.ConfigVersion == provider.KnowledgeArticlePurposePromptVersion {
			if _, err := w.store.HoldKnowledgeBudget(ctx, job.ID, string(job.JobType), job.Automated, tc.Provider, model, snapshot.Request.Estimate); err != nil {
				return fmt.Errorf("预算检查拒绝任务: %w", err)
			}
			return nil
		}
	}
	in, out := budgetEstimateUnits(string(job.JobType))
	if _, err := w.store.HoldBudget(ctx, job.ID, string(job.JobType), job.Automated, tc.Provider, model, in, out); err != nil {
		return fmt.Errorf("预算检查拒绝任务: %w", err)
	}
	return nil
}

// jobReceiptUsage 返回任务本次执行已落账的 receipt 数与已知费用合计。
func (w *Worker) jobReceiptUsage(ctx context.Context, jobID string) (int, int64) {
	var n int64
	var cost sql.NullFloat64
	if err := w.store.DB.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(estimated_cost),0) FROM usage_records WHERE receipt_id LIKE ? AND estimated_cost IS NOT NULL`,
		jobID+":%").Scan(&n, &cost); err != nil {
		return 0, 0
	}
	return int(n), int64(cost.Float64)
}

// settleJobBudget 成功结算：实际费用 = 已落账 receipt 的已知费用合计。
func (w *Worker) settleJobBudget(ctx context.Context, job *models.ProcessingJob) {
	known, actual := w.jobReceiptUsage(ctx, job.ID)
	if (job.JobType == models.JobKnowledgeArticle || job.JobType == models.JobWeeklyReview || job.JobType == models.JobTranscribe || job.JobType == models.JobKnowledgeEmbedding || job.JobType == models.JobKnowledgeRerank || job.JobType == models.JobQuestionStudy) && known == 0 {
		if exec, err := w.store.GetJobExecution(ctx, job.ID); err == nil && exec.RemoteCallStarted {
			_ = w.store.MarkBudgetPendingRemote(ctx, job.ID)
			return
		}
	}
	if err := w.store.SettleBudget(ctx, job.ID, actual); err != nil && !errors.Is(err, store.ErrNotFound) {
		log.Printf("任务 %s 预算结算失败: %v", job.ID, err)
	}
}

// finalizeJobBudgetOnFailure 失败收尾（B02/B04）：按持久调用边界与结果已知性分类。
//   - 已获得远端结果（有已知费用 receipt）→ 按实际费用结算；
//   - 已到达远端调用边界（remote_call_started 持久标记）但无 receipt → 远端结果
//     未知，转 pending_remote 保留待处理，不假定未知调用免费；
//   - 未到达调用边界（调用前失败）→ 明确释放 released_no_call。
//
// 重复调用幂等；分类依据是持久化状态，不使用进程内存，也不凭 receipt 反推。
func (w *Worker) finalizeJobBudgetOnFailure(ctx context.Context, job *models.ProcessingJob) {
	receipts, cost := w.jobReceiptUsage(ctx, job.ID)
	if receipts > 0 {
		if err := w.store.SettleBudget(ctx, job.ID, cost); err != nil && !errors.Is(err, store.ErrNotFound) {
			log.Printf("任务 %s 预算按已落账结果结算失败: %v", job.ID, err)
		}
		return
	}
	started := false
	if exec, err := w.store.GetJobExecution(ctx, job.ID); err == nil {
		started = exec.RemoteCallStarted
	}
	if started {
		if err := w.store.MarkBudgetPendingRemote(ctx, job.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			log.Printf("任务 %s 预算转为待处理失败: %v", job.ID, err)
		}
		return
	}
	if err := w.store.ReleaseBudget(ctx, job.ID, false); err != nil && !errors.Is(err, store.ErrNotFound) {
		log.Printf("任务 %s 预算释放失败: %v", job.ID, err)
	}
}

// markRemoteCallStarted 在发起远端模型调用前持久化调用边界（B02/R02-b）。
// 标记失败只记日志：宁可把调用前失败保守归入“结果未知”，也不遗漏未知调用。
func (w *Worker) markRemoteCallStarted(ctx context.Context, job *models.ProcessingJob) {
	if err := w.store.MarkJobRemoteCallStarted(ctx, job.ID); err != nil {
		log.Printf("任务 %s 记录远端调用边界失败: %v", job.ID, err)
	}
}

func (w *Worker) heartbeatLoop(ctx context.Context, jobID string) {
	t := time.NewTicker(heartbeatEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := w.store.HeartbeatJob(ctx, jobID, leaseDuration); err != nil {
				log.Printf("任务 %s 心跳失败: %v", jobID, err)
			}
		}
	}
}

// processJob 执行一个已领取任务（不处理终态写回）。
func (w *Worker) processJob(ctx context.Context, job *models.ProcessingJob) error {
	if job.JobType == models.JobKnowledgeRerank {
		return w.doKnowledgeRerank(ctx, job)
	}
	if job.JobType == models.JobKnowledgeEmbedding {
		return w.doKnowledgeEmbedding(ctx, job)
	}
	if job.JobType == models.JobQuestionStudy {
		if job.SourceType == "study_chat" {
			return w.doLegacyStudy(ctx, job)
		}
		return w.doQuestionStudy(ctx, job)
	}
	if job.JobType == models.JobLearningExport {
		if err := w.store.CheckRunControl(ctx, job.ID); err != nil {
			return err
		}
		if w.localExport == nil {
			return fmt.Errorf("学习成果导出执行器未配置")
		}
		return w.localExport(ctx, job)
	}
	if handled, err := w.resumeTranscriptionJob(ctx, job); handled {
		return err
	}

	// B04：付费任务在构建 Provider 之前做全局预算检查并预占在途预估；
	// 预算不足/未配价格/日限额超限以显式错误失败（可见原因，不无限重试）。
	if err := w.holdJobBudget(ctx, job); err != nil {
		return err
	}
	// R04：来源访问策略在执行时仍动态检查——冻结输入不绕过 LocalOnly、
	// 失效或 Owner 撤销授权。
	if err := w.enforceSourceSendPolicy(ctx, job); err != nil {
		return err
	}
	bundle, err := w.bundleFor(job)
	if err != nil {
		return err
	}
	if job.JobType == models.JobTranscribe {
		if job.SourceType == "voice_note" {
			return w.doVoiceASR(ctx, job, bundle)
		}
		return w.doTranscribe(ctx, job, bundle)
	}
	if run := providerJobHandlers[job.JobType]; run != nil {
		return run(w, ctx, job, bundle)
	}
	return fmt.Errorf("未知 job_type: %s", job.JobType)
}

var providerJobHandlers = map[models.JobType]func(*Worker, context.Context, *models.ProcessingJob, *provider.ProviderBundle) error{
	models.JobKnowledgeArticle:  (*Worker).doKnowledgeArticle,
	models.JobWeeklyReview:      (*Worker).doWeeklyReview,
	models.JobAnalyze:           (*Worker).doAnalyze,
	models.JobDigest:            (*Worker).doDigest,
	models.JobHighlight:         (*Worker).doHighlightJob,
	models.JobNarration:         (*Worker).doNarrationJob,
	models.JobKeypointQuality:   (*Worker).doKeypointQualityJob,
	models.JobDigestRewrite:     (*Worker).doDigestRewriteJob,
	models.JobDJPlan:            (*Worker).doDJPlanJob,
	models.JobIdeationDiagnosis: (*Worker).doIdeationDiagnosisJob,
	models.JobClaimReview:       (*Worker).doClaimReviewJob,
	models.JobStyleReview:       (*Worker).doStyleReviewJob,
	models.JobCuratorBrief:      (*Worker).doCuratorBriefJob,
	models.JobClaimWriting:      (*Worker).doClaimWritingJob,
	models.JobClaimRevision:     (*Worker).doClaimRevisionJob,
	models.JobPracticeReview:    (*Worker).doPracticeReviewJob,
	models.JobTranslate:         (*Worker).doTranslateJob,
}

func (w *Worker) resumeTranscriptionJob(ctx context.Context, job *models.ProcessingJob) (bool, error) {
	// A paid response can be applied without an API key, a new budget hold or a
	// reachable endpoint. Validate its identity in the transcription module.
	if job.JobType != models.JobTranscribe {
		return false, nil
	}
	ex, e := w.store.GetJobExecution(ctx, job.ID)
	if e != nil {
		return true, e
	}
	if ex.CheckpointJSON == "" && ex.RemoteCallStarted {
		if e = w.store.SaveJobResult(ctx, job.ID, "", models.JobResultUnknown); e != nil {
			return true, e
		}
		return true, fmt.Errorf("转录远端结果未知，请显式重试；没有自动重发")
	}
	if ex.CheckpointJSON != "" {
		var cp transcriptionCheckpoint
		if json.Unmarshal([]byte(ex.CheckpointJSON), &cp) != nil || cp.Result != nil || cp.Pending != nil {
			if job.SourceType == "voice_note" {
				return true, w.doVoiceASR(ctx, job, &provider.ProviderBundle{})
			}
			return true, w.doTranscribe(ctx, job, &provider.ProviderBundle{})
		}
		// A partial checkpoint without an unresolved request needs normal budget,
		// source policy and provider setup before dispatching the remaining chunks.
	}
	return false, nil
}

// doTranscribe：确保 EvidenceAudio 持久化 → 转录 → 存 transcript → 入队 analyze。
func (w *Worker) doTranscribe(ctx context.Context, job *models.ProcessingJob, bundle *provider.ProviderBundle) error {
	w.setSourceStatus(ctx, job, models.StatusTranscribing)

	// 0) 节目入口必须先确认转录模型支持时间戳：纯文本模型无法产生 Segment，
	// 也就无法为知识卡与引用提供可核验时间范围。此时在下载与计费前给出可操作反馈，
	// 而不是等供应商返回后再报错。个人语音笔记不走本函数，可用纯文本模型。
	if bundle.Transcription != nil {
		if tc, err := w.taskConfigFor(job); err == nil && !provider.SupportsTimestamps(bundle.Transcription.Name(), tc.Model) {
			return provider.TimestampUnsupportedError(bundle.Transcription.Name(), tc.Model)
		}
	}

	// 1) 持久化标准化 EvidenceAudio（幂等：已存在且校验通过则复用）
	evidencePath, err := w.ensureEvidence(ctx, job)
	if err != nil {
		return fmt.Errorf("持久化证据音频: %w", err)
	}

	cp, err := w.transcribeDurably(ctx, job, bundle.Transcription, evidencePath)
	if err != nil {
		return err
	}
	if err := w.enforceSourceSendPolicy(ctx, job); err != nil {
		return fmt.Errorf("检查来源访问策略: %w", err)
	}
	return w.store.CommitSourceTranscription(ctx, job, cp.Provider, cp.Model, cp.Result)
}

// doAnalyze：读当前 Transcript 版本 → 调 provider 分析（模型返回 Segment ID）→
// 证据校验（Citation 存在性 + 金句逐字）→ 创建不可变 KnowledgeCard ArtifactVersion。
func (w *Worker) doAnalyze(ctx context.Context, job *models.ProcessingJob, bundle *provider.ProviderBundle) error {
	w.setSourceStatus(ctx, job, models.StatusAnalyzing)

	av, err := w.store.GetCurrentVersion(ctx, job.SourceType, job.SourceID, store.KindTranscript)
	if err != nil {
		return fmt.Errorf("读取当前转录版本: %w", err)
	}
	var payload provider.TranscriptPayload
	if err := json.Unmarshal([]byte(av.Payload), &payload); err != nil {
		return fmt.Errorf("解析转录载荷: %w", err)
	}

	// 模型只引用 Segment.ID；程序负责时间范围解析与证据校验（ADR-0008）
	w.markRemoteCallStarted(ctx, job)
	analysis, err := bundle.Analysis.Analyze(payload.Text, payload.Segments)
	if err != nil {
		return fmt.Errorf("分析: %w", err)
	}
	validated, err := provider.ValidateCard(analysis.Card, payload.Segments)
	if err != nil {
		return fmt.Errorf("证据校验: %w", err)
	}

	contentJSON, _ := json.Marshal(validated)
	analysisModel := analysis.Model
	if analysisModel == "" {
		analysisModel = "unknown"
	}
	version, err := w.store.CreateArtifactVersion(ctx, job.SourceType, job.SourceID,
		store.KindKnowledgeCard, bundle.Analysis.Name(), analysisModel, "1", job.ID, string(contentJSON))
	if err != nil {
		return fmt.Errorf("创建卡片版本: %w", err)
	}
	if err := w.store.SetCurrentVersion(ctx, job.SourceType, job.SourceID, store.KindKnowledgeCard, version); err != nil {
		return fmt.Errorf("设置当前卡片版本: %w", err)
	}
	w.setSourceStatus(ctx, job, models.StatusProcessed)
	if w.onProcessed != nil {
		w.onProcessed(ctx, job.SourceType, job.SourceID, validated.Title, validated.Summary.Text)
	}

	// 更新分段级搜索索引（幂等：先删后插，Roadmap Phase 5）
	_ = w.store.IndexSearch(ctx, job.SourceType, job.SourceID, validated.Title, validated.Summary.Text, payload.Segments)

	// 刷新 KeyPoint 全局索引（ADR-0017）
	sourceTitle := ""
	if ep, err := w.store.GetEpisodeByID(ctx, job.SourceID); err == nil {
		sourceTitle = ep.Title
	} else if up, err := w.store.GetUploadByID(ctx, job.SourceID); err == nil {
		sourceTitle = up.OriginalFilename
	}
	if stats, err := w.store.IndexKeyPoints(ctx, job.SourceType, job.SourceID, sourceTitle, version, validated, payload.Segments); err != nil {
		log.Printf("任务 %s KeyPoint 索引刷新失败（不阻塞）: %v", job.ID, err)
	} else {
		if stats != nil && (stats.Updated > 0 || stats.New > 0 || stats.Staled > 0) {
			log.Printf("任务 %s 重点协调: kept=%d updated=%d new=%d staled=%d removed=%d changes=%d",
				job.ID, stats.Kept, stats.Updated, stats.New, stats.Staled, stats.Removed, stats.MaterialChanges)
		}
		// R05：分析索引完成后幂等入队质量判定。knowledge 与 knowledge_dj 深度均获得
		// 质量步骤；DJ 链不依赖质量全部通过（判定是独立任务，失败不回抹卡片）。
		if _, err := w.EnqueueKeypointQualityJob(ctx, job.SourceType, job.SourceID, version); err != nil {
			log.Printf("任务 %s 衔接重点质量判定失败: %v", job.ID, err)
		}
	}

	w.recordCallUsage(ctx, job, "analysis", bundle.Analysis.Name(), analysisModel, analysis.Usage)

	// B08：统一编排——分析完成后按深度/来源衔接高光任务（高光成功后再衔接解说）：
	//   手动处理：始终衔接（替代旧内联高光/解说）；
	//   自动处理：knowledge_dj 深度衔接；knowledge 深度与旧无快照自动任务止于 KeyPoint。
	// 衔接失败必须可见（B09 进度页展示），但不回抹已完成的卡片。
	if !job.Automated || jobSnapshotDepth(ctx, w, job) == string(models.DepthKnowledgeDJ) {
		if _, err := w.store.EnqueueHighlightJobWithChain(ctx, job.SourceType, job.SourceID, true); err != nil {
			log.Printf("任务 %s 衔接高光任务失败: %v", job.ID, err)
		}
	}
	return nil
}

// jobSnapshotDepth 读取任务冻结快照中的处理深度；无快照（旧任务）返回 knowledge 语义的空串。
func jobSnapshotDepth(ctx context.Context, w *Worker, job *models.ProcessingJob) string {
	exec, err := w.store.GetJobExecution(ctx, job.ID)
	if err != nil {
		return ""
	}
	var snapshot struct {
		ProcessingDepth string `json:"processing_depth"`
	}
	_ = json.Unmarshal([]byte(exec.InputSnapshotJSON), &snapshot)
	return snapshot.ProcessingDepth
}

// doHighlight 生成高光片段并存为独立 ArtifactVersion（ADR-0016）。
// 流程：调 HighlightProvider.GenerateHighlights → ValidateHighlightSet 校验
// （Citation 必须引用真实 Segment）→ CreateArtifactVersion（kind=highlight）
// → SetCurrentVersion 指向新版本。
// 失败不阻塞主流程（KnowledgeCard 已成功）；Highlight 是可选增强。
func (w *Worker) doHighlight(ctx context.Context, job *models.ProcessingJob, bundle *provider.ProviderBundle, segments []provider.Segment) error {
	w.markRemoteCallStarted(ctx, job)
	raw, err := bundle.Highlight.GenerateHighlights(segments)
	if err != nil {
		return fmt.Errorf("生成高光: %w", err)
	}
	validated, err := provider.ValidateHighlightSet(raw, segments)
	if err != nil {
		return fmt.Errorf("高光校验: %w", err)
	}
	highlightModel := raw.Model
	if highlightModel == "" {
		highlightModel = "unknown"
	}
	contentJSON, _ := json.Marshal(validated)
	version, err := w.store.CreateArtifactVersion(ctx, job.SourceType, job.SourceID,
		store.KindHighlight, bundle.Highlight.Name(), highlightModel, "1", job.ID, string(contentJSON))
	if err != nil {
		return fmt.Errorf("创建高光版本: %w", err)
	}
	w.recordCallUsage(ctx, job, "highlight", bundle.Highlight.Name(), highlightModel, raw.Usage)
	return w.store.SetCurrentVersion(ctx, job.SourceType, job.SourceID, store.KindHighlight, version)
}

// HighlightName 返回高光 Provider 名（供 worker 记录）。
func (w *Worker) HighlightName() string { return "groq" }

// ensureEvidence 确保 Source 的标准化 EvidenceAudio 已持久化并校验，返回文件路径。
// 幂等：evidence_audio 已记录且文件存在（按 sha256 校验）时直接复用。
func (w *Worker) ensureEvidence(ctx context.Context, job *models.ProcessingJob) (string, error) {
	rel := fmt.Sprintf("%s_%s.mp3", job.SourceType, job.SourceID)
	path := filepath.Join(w.evidenceDir, rel)
	if reusable, ok := w.reusableEvidencePath(ctx, job, path); ok {
		return reusable, nil
	}
	var rawPath string
	var cleanup func()
	var err error
	if w.rawAudioFor != nil {
		rawPath, cleanup, err = w.rawAudioFor(ctx, job)
	} else {
		rawPath, cleanup, err = w.fetchRawAudio(ctx, job)
	}
	if err != nil {
		return "", err
	}
	defer cleanup()
	return w.transcodeEvidence(ctx, job, rawPath, path, rel)
}

func (w *Worker) reusableEvidencePath(ctx context.Context, job *models.ProcessingJob, path string) (string, bool) {
	ev, err := w.store.GetEvidenceAudio(ctx, job.SourceType, job.SourceID)
	if err != nil || ev.Status != "ready" {
		return "", false
	}
	if !filepath.IsLocal(ev.RelPath) {
		return "", false
	}
	recordedPath := filepath.Join(w.evidenceDir, ev.RelPath)
	// The persisted path is authoritative, including restored WAV evidence.
	// Resolve both paths before reading so a symlink cannot escape the evidence root.
	root, err := filepath.EvalSymlinks(w.evidenceDir)
	if err != nil {
		return "", false
	}
	path, err = filepath.EvalSymlinks(filepath.Join(root, ev.RelPath))
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > maxAudioSize {
		return "", false
	}
	// 旧证据复用条件：文件仍可播放且时长在可处理范围内。是否超过单次上传上限
	// 不再决定复用——超过时由转录路径分块上传，证据本身不需要重新转码。
	if fi.Size() > maxTranscriptionUploadBytes {
		if dur, derr := audioDuration(path); derr != nil || dur <= 0 || dur > maxChunkedEvidenceDurationSeconds {
			return "", false
		}
	}
	hash, err := filehash.SHA256(path)
	if err != nil || hash != ev.SHA256 {
		return "", false
	}
	return recordedPath, true
}

func (w *Worker) transcodeEvidence(ctx context.Context, job *models.ProcessingJob, rawPath, path, rel string) (string, error) {
	tmpPath := path + ".part"
	duration, err := audioDuration(rawPath)
	if err != nil {
		return "", fmt.Errorf("读取音频时长: %w", err)
	}
	// 证据音频只按播放音质选择码率；ASR 上传限制由 transcribeAudioPath 分块解决。
	bitrate, err := evidenceBitrateKbps(duration)
	if err != nil {
		return "", err
	}
	if err := transcodeAudio(rawPath, tmpPath, bitrate); err != nil {
		os.Remove(tmpPath)
		return "", fmt.Errorf("音频转码失败: %w", err)
	}
	sha, err := filehash.SHA256(tmpPath)
	if err != nil {
		os.Remove(tmpPath)
		return "", err
	}
	fi, err := os.Stat(tmpPath)
	if err != nil {
		os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return "", fmt.Errorf("落盘证据音频: %w", err)
	}
	if err := w.store.UpsertEvidenceAudio(ctx, job.SourceType, job.SourceID, rel, "mp3", fi.Size(), sha); err != nil {
		return "", err
	}

	// 证据已持久化：upload 的原始输入可以删除（ADR-0005：先落盘校验，后删原始输入）
	if job.SourceType == models.SourceUpload {
		if rawPath != path {
			_ = os.Remove(rawPath)
		}
	}
	return path, nil
}

// fetchRawAudio 获取原始音频并返回路径与清理函数。
// episode：从外链下载到临时目录（清理删除）；upload：读取已落盘原始文件（无清理）。
func (w *Worker) fetchRawAudio(ctx context.Context, job *models.ProcessingJob) (string, func(), error) {
	if job.SourceType == models.SourceEpisode {
		ep, err := w.store.GetEpisodeByID(ctx, job.SourceID)
		if err != nil {
			return "", nil, err
		}
		path, err := w.downloadAudio(ctx, ep.AudioURL)
		if err != nil {
			return "", nil, fmt.Errorf("下载音频: %w", err)
		}
		return path, func() { os.Remove(path) }, nil
	}
	// upload：原始文件在 tempDir/uploads/<id>（handlers 落盘；证据持久化后会被删除）
	rawPath := filepath.Join(w.tempDir, "uploads", job.SourceID)
	if _, err := os.Stat(rawPath); err != nil {
		return "", nil, fmt.Errorf("上传音频文件不存在: %w", err)
	}
	return rawPath, func() {}, nil
}

// downloadAudio 下载 URL 到临时文件。复用 SSRF 防护客户端（逐跳重定向校验 + 私网拦截）。
func (w *Worker) downloadAudio(ctx context.Context, audioURL string) (string, error) {
	if err := safehttp.ValidateURL(audioURL); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, audioURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("下载音频 HTTP %d", resp.StatusCode)
	}
	ext := guessAudioExt(audioURL)
	tmpFile, err := os.CreateTemp(w.tempDir, "cwp-audio-*"+ext)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(tmpFile, safehttp.LimitBody(resp.Body, maxAudioSize)); err != nil {
		tmpFile.Close()
		os.Remove(tmpFile.Name())
		return "", err
	}
	tmpFile.Close()
	return tmpFile.Name(), nil
}

// ---- 可恢复 Purge（ADR-0012）----

// ResumePurges 恢复所有 pending 的 purge：先删文件（幂等），再事务性删 DB 行。
// 任一步崩溃后重启可继续，不会只删一半。
func (w *Worker) ResumePurges(ctx context.Context) error {
	purges, err := w.store.ListPendingPurges(ctx)
	if err != nil {
		return err
	}
	for _, p := range purges {
		if err := w.resumePurge(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

func (w *Worker) resumePurge(ctx context.Context, p *models.Purge) error {
	audio, err := w.purgeRecordedAudio(ctx, p)
	if err != nil {
		return err
	}
	// 1) 删除文件（EvidenceAudio + upload 原始文件；不存在视为已删，幂等）
	for _, path := range []string{
		filepath.Join(w.evidenceDir, fmt.Sprintf("%s_%s.mp3", p.SourceType, p.SourceID)),
		filepath.Join(w.tempDir, "uploads", p.SourceID),
	} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("purge 删除文件 %s: %w", path, err)
		}
	}
	if audio != nil && audio.SHA256 != "" {
		if err := w.purgeHighlightClips(ctx, audio.SHA256); err != nil {
			return err
		}
	}
	if err := w.purgeSourceRelations(ctx, p); err != nil {
		return err
	}
	if err := w.purgeSourceDerivatives(ctx, p); err != nil {
		return err
	}
	// 3) 事务性删除 DB 行
	if err := w.store.DeleteSourceRows(ctx, p.SourceType, p.SourceID); err != nil {
		return fmt.Errorf("purge 删除 DB 行（%s/%s）: %w", p.SourceType, p.SourceID, err)
	}
	if err := w.CleanupVoiceFiles(ctx); err != nil {
		return err
	}
	return w.store.MarkPurgeDone(ctx, p.ID)
}

func (w *Worker) purgeRecordedAudio(ctx context.Context, p *models.Purge) (*models.EvidenceAudio, error) {
	// Keep the audio row until its actual file is gone. The DB deletion below
	// is the last phase, so an interrupted purge can resolve this path again.
	audio, audioErr := w.store.GetEvidenceAudio(ctx, p.SourceType, p.SourceID)
	if audioErr != nil && !errors.Is(audioErr, store.ErrNotFound) {
		return nil, fmt.Errorf("purge 读取原音位置: %w", audioErr)
	}
	if audio != nil {
		if !filepath.IsLocal(audio.RelPath) {
			return nil, fmt.Errorf("purge 原音路径不在证据目录内")
		}
		root, err := os.OpenRoot(w.evidenceDir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("purge 打开证据目录: %w", err)
		}
		if root != nil {
			err = root.Remove(audio.RelPath)
			root.Close()
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("purge 删除已记录原音: %w", err)
			}
		}
	}
	return audio, nil
}

func (w *Worker) purgeHighlightClips(ctx context.Context, audioSHA256 string) error {
	// 1b) 删除该源音频派生的高光片段缓存（ADR-0032）：按音频 sha256 定位，
	// 片段可由原音重建，因此先删文件再删缓存行；片段目录独立于 evidence。
	paths, err := w.store.DeleteHighlightClipsForSource(ctx, audioSHA256)
	if err != nil {
		return fmt.Errorf("purge 读取片段缓存: %w", err)
	}
	for _, rel := range paths {
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("purge 片段路径不在片段目录内")
		}
		if err := os.Remove(filepath.Join(w.clipDir, rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("purge 删除片段 %s: %w", rel, err)
		}
	}
	return nil
}

func (w *Worker) purgeSourceRelations(ctx context.Context, p *models.Purge) error {
	// 2) 删除 KeyPoint 索引 + 标注/收藏/集合成员（ADR-0017）
	if err := w.store.InvalidateAndDeleteKeyPointsForSource(ctx, p.SourceType, p.SourceID); err != nil {
		return fmt.Errorf("purge 原子撤销文章证据并删除 KeyPoint（%s/%s）: %w", p.SourceType, p.SourceID, err)
	}
	for _, statement := range []string{
		`DELETE FROM annotations WHERE source_type=? AND source_id=?`,
		`DELETE FROM pins WHERE source_type=? AND source_id=?`,
		`DELETE FROM collection_items WHERE source_type=? AND source_id=?`,
	} {
		if _, err := w.store.DB.ExecContext(ctx, statement, string(p.SourceType), p.SourceID); err != nil {
			return fmt.Errorf("purge 删除素材关系（%s/%s）: %w", p.SourceType, p.SourceID, err)
		}
	}
	// R14：以该来源为依据的研究缺口重新阻断（resolved → open），
	// 受影响提案的已确认 Brief 标待复核。
	if err := w.store.InvalidateResearchResolutions(ctx, p.SourceType, p.SourceID); err != nil {
		return fmt.Errorf("purge 失效研究缺口依据（%s/%s）: %w", p.SourceType, p.SourceID, err)
	}
	return nil
}

func (w *Worker) purgeSourceDerivatives(ctx context.Context, p *models.Purge) error {
	// ADR-0018：删除 GeneratedDerivative 产物（Paraphrase / StudySession），
	// 使 PersonalKnowledgeBase 中指向该 Source 的 Citation 与 Reference 一并失效。
	if err := w.store.DeleteParaphrasesForSource(ctx, p.SourceType, p.SourceID); err != nil {
		return err
	}
	if err := w.store.DeleteReviewQuestionsForSource(ctx, p.SourceType, p.SourceID); err != nil {
		return fmt.Errorf("删除练习问题: %w", err)
	}
	if err := w.store.DeleteSegmentTranslationsForSource(ctx, p.SourceType, p.SourceID); err != nil {
		return fmt.Errorf("删除对齐译文: %w", err)
	}
	if err := w.store.DeleteStudySessionsForSource(ctx, p.SourceType, p.SourceID); err != nil {
		return err
	}
	if err := w.store.DeleteNarrationsForSource(ctx, p.SourceType, p.SourceID); err != nil {
		return err
	}
	if err := w.store.DeleteEpisodeDigestsForSource(ctx, p.SourceType, p.SourceID); err != nil {
		return err
	}
	return nil
}

// PurgeSource 发起并立即执行一次 Purge（Owner 显式发起，ADR-0012）。
func (w *Worker) PurgeSource(ctx context.Context, sourceType models.SourceType, sourceID string) error {
	if err := w.store.CreatePurgeIntent(ctx, sourceType, sourceID); err != nil {
		return err
	}
	return w.ResumePurges(ctx)
}

func (w *Worker) setSourceStatus(ctx context.Context, job *models.ProcessingJob, status models.EpisodeProcessingStatus) {
	if job.SourceType == "voice_note" {
		return
	}
	if job.SourceType == models.SourceEpisode {
		_ = w.store.UpdateEpisodeStatus(ctx, job.SourceID, status)
	} else {
		_ = w.store.UpdateUploadStatus(ctx, job.SourceID, status)
	}
}

func (w *Worker) markSourceFailed(ctx context.Context, job *models.ProcessingJob) {
	w.setSourceStatus(ctx, job, models.StatusFailedEp)
}

// ptrStr 安全解引用 *string，nil 返回空串。
func ptrStr(p *string) string {
	if p != nil {
		return *p
	}
	return ""
}

// doNarration 为当前 HighlightSet 的每个 Gist 合成一段 Narration（解说音轨，ADR-0019）。
//
// 触发：紧接 doHighlight 成功后（analyze 流水线末尾），失败不阻塞主流程。
// 依赖：读当前 Highlight 版本（取已校验的 Gist 与 Highlight.ID）。
// 容错：
//   - Narration Provider 不可用（缺 TTS 凭证）→ 跳过、记 log、不阻塞。
//   - 单段合成失败 → 跳过该段、继续其他段、记 log。
//   - 已存在该 (highlight_id, voice, model) 的 Narration → 跳过（幂等，避免重复合成）。
//
// 存储位置：w.narrationDir/{sourceType}_{sourceID}_{highlightID}_{version}.wav，独立于 evidence 目录。
func (w *Worker) doNarration(ctx context.Context, job *models.ProcessingJob, bundle *provider.ProviderBundle) error {
	if bundle.Narration == nil || !bundle.Narration.Available() {
		log.Printf("任务 %s Narration Provider 不可用，跳过合成（不阻塞）", job.ID)
		return nil
	}
	hs, err := w.currentHighlightSet(ctx, job)
	if err != nil {
		return err
	}
	if len(hs.Highlights) == 0 {
		return nil
	}
	existing, err := w.store.ListCurrentNarrationsForSource(ctx, job.SourceType, job.SourceID)
	if err != nil {
		return fmt.Errorf("读取已有 Narration 失败: %w", err)
	}
	providerName := bundle.Narration.Name()
	for _, h := range hs.Highlights {
		if err := w.narrateHighlight(ctx, job, bundle.Narration, providerName, h, existing); err != nil {
			return err
		}
	}
	return nil
}

func (w *Worker) currentHighlightSet(ctx context.Context, job *models.ProcessingJob) (provider.HighlightSet, error) {
	version, err := w.store.GetCurrentVersion(ctx, job.SourceType, job.SourceID, store.KindHighlight)
	if err != nil {
		return provider.HighlightSet{}, fmt.Errorf("读取当前高光版本失败: %w", err)
	}
	var highlights provider.HighlightSet
	if err := json.Unmarshal([]byte(version.Payload), &highlights); err != nil {
		return provider.HighlightSet{}, fmt.Errorf("解析高光载荷失败: %w", err)
	}
	return highlights, nil
}

func (w *Worker) narrateHighlight(ctx context.Context, job *models.ProcessingJob, narration provider.NarrationProvider, providerName string, highlight provider.Highlight, existing map[string]*store.NarrationRow) error {
	if highlight.ID == "" || highlight.Gist == "" {
		return nil
	}
	if current, ok := existing[highlight.ID]; ok && current.Provider == providerName {
		return nil
	}
	nextVersion := w.nextNarrationVersion(ctx, job.SourceType, job.SourceID, highlight.ID)
	relPath := fmt.Sprintf("%s_%s_%s_%d.wav", job.SourceType, job.SourceID, highlight.ID, nextVersion)
	outPath := filepath.Join(w.narrationDir, relPath)
	if err := os.MkdirAll(w.narrationDir, 0o755); err != nil {
		return fmt.Errorf("创建 narrations 目录: %w", err)
	}
	result, err := narration.Synthesize(highlight.Gist, "", outPath)
	if err != nil {
		log.Printf("任务 %s Highlight %s 的 Narration 合成失败（跳过该段）: %v", job.ID, highlight.ID, err)
		return nil
	}
	duration, _ := audioDuration(outPath)
	if duration < 0 {
		duration = 0
	}
	if _, err := w.store.CreateNarration(ctx, job.SourceType, job.SourceID, highlight.ID, result.Voice, result.Model, relPath, duration, result.CharCount, providerName); err != nil {
		log.Printf("任务 %s Highlight %s 的 Narration 写库失败（音频已合成）: %v", job.ID, highlight.ID, err)
	}
	// B03：本地 TTS 是确定零成本调用（无远端计费单位），按合成字符计量、费用记 0。
	_ = w.store.RecordUsageReceipt(ctx, models.UsageReceipt{
		ReceiptID:   fmt.Sprintf("%s:narration:%s", job.ID, highlight.ID),
		AttemptID:   fmt.Sprintf("%s:%d", job.ID, job.AttemptCount),
		Operation:   "narration",
		Provider:    providerName,
		Model:       result.Model,
		InputUnits:  result.CharCount,
		OutputUnits: int(duration),
		CostKnown:   true,
	})
	return nil
}

// nextNarrationVersion 返回某 highlight_id 下一个版本号（用于预生成文件名）。
// 与 CreateNarration 的版本号计算独立，并发下 CreateNarration 的 UNIQUE 会兜底；
// 文件名版本号与 DB version 偶尔不一致（并发重生成）可接受——relpath 仅是文件名，真理在 DB。
func (w *Worker) nextNarrationVersion(ctx context.Context, sourceType models.SourceType, sourceID, highlightID string) int {
	// 简化：直接查当前 MAX(version)+1；与 CreateNarration 内部逻辑重复但可接受（文件名不要求严格一致）。
	cur, err := w.store.GetCurrentNarration(ctx, sourceType, sourceID, highlightID)
	if err != nil {
		return 1
	}
	return cur.Version + 1
}

// recordCallUsage 以任务 attempt + 远端调用身份记账（B03）。
// receipt 唯一：同一任务同一阶段的重复记账（重放/恢复）不重复累计；
// 价格未知时记 NULL（不显示为免费），本地零成本调用记确定 0。
func (w *Worker) recordCallUsage(ctx context.Context, job *models.ProcessingJob, operation, providerName, model string, usage provider.TaskUsage) {
	receipt := fmt.Sprintf("%s:%s", job.ID, operation)
	receiptErr := w.store.RecordUsageReceipt(ctx, models.UsageReceipt{
		ReceiptID:   receipt,
		AttemptID:   fmt.Sprintf("%s:%d", job.ID, job.AttemptCount),
		Operation:   operation,
		Provider:    providerName,
		Model:       model,
		InputUnits:  usage.InputUnits,
		OutputUnits: usage.OutputUnits,
	})
	if receiptErr == nil && (usage.InputUnits > 0 || usage.OutputUnits > 0) {
		costCents, known, err := w.store.ResolveUsageCost(ctx, providerName, model, usage.InputUnits, usage.OutputUnits)
		if err == nil && known {
			// 已知价格：补写费用到同一 receipt 行（幂等更新，非第二次调用）。
			_ = w.store.UpdateUsageCost(ctx, receipt, costCents)
		}
	}
	if receiptErr != nil {
		log.Printf("任务 %s 记账失败（operation=%s）: %v", job.ID, operation, receiptErr)
	}
}
