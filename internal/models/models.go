// Package models 定义跨包共享的领域类型（领域词汇见 CONTEXT.md）。
//
// 涵盖：多态来源（SourceType：episode/upload）、处理任务与状态机（JobType/JobStatus）、
// 播客/单集/上传、证据音频、不可变产物版本、Purge、实例设置与 Citation/Reference
// 关系种类。本包不依赖任何其它 internal 包，是领域层的稳定地基。
package models

// SourceType 多态来源抽象。
type SourceType string

const (
	// SourceEpisode 来源类型：播客单集。
	SourceEpisode SourceType = "episode"
	// SourceUpload 来源类型：手动上传。
	SourceUpload SourceType = "upload"
	// SourceDocument 来源类型：不可变文本证据文档。
	SourceDocument SourceType = "document"
)

// JobType 处理任务类型。
type JobType string

const (
	// JobTranscribe 处理任务类型：转录。
	JobTranscribe JobType = "transcribe"
	// JobAnalyze 处理任务类型：分析生成知识卡片。
	JobAnalyze JobType = "analyze"
	// JobDigest 处理任务类型：生成 EpisodeDigest 单集精读文（ADR-0023）。
	JobDigest JobType = "episode_digest"
	// JobHighlight 高光独立任务（B06）：从冻结的 Transcript 版本生成 HighlightSet。
	JobHighlight JobType = "highlight"
	// JobNarration 解说独立任务（B07）：从冻结的高光版本合成解说音轨。
	JobNarration JobType = "narration"
	// JobKeypointQuality 重点质量判定任务（K02）：对指定卡片版本的重点执行可解释判定。
	JobKeypointQuality JobType = "keypoint_quality"
	// JobDigestRewrite 渠道改写独立任务（G06）：输入为指定精读修订与渠道。
	JobDigestRewrite JobType = "digest_rewrite"
	// JobDJPlan DJ 播放清单编排任务（D02）：输入为冻结的高光版本与目标时长。
	JobDJPlan JobType = "dj_plan"
	// JobIdeationDiagnosis 构思诊断任务（C03）：对冻结轮次执行材料诊断。
	JobIdeationDiagnosis JobType = "ideation_diagnosis"
	// JobCuratorBrief 持久 Curator 任务（R17）：接受提案后生成可编辑 Brief 修订。
	JobCuratorBrief JobType = "curator_brief"
	// JobClaimWriting v2 写作任务（C10）：确认 Brief 后生成带 ClaimMap 的文章。
	JobClaimWriting JobType = "claim_writing"
	// JobClaimReview 独立语义审校任务（C11）：检查主张归因与授权。
	JobClaimReview JobType = "claim_review"
	// JobStyleReview 独立风格审校任务（R20）：检查风格约束与目标篇幅。
	JobStyleReview JobType = "style_review"
	// JobClaimRevision claim-aware AI 修订任务（R21）：基于原授权范围与审校反馈
	// 修改现有修订，输出完整新正文 + 完整 ClaimMap。
	JobClaimRevision JobType = "claim_revision"
	// JobKnowledgeArticle executes one durable automatic-article stage.
	JobKnowledgeArticle JobType = "knowledge_article"
	// JobWeeklyReview generates frozen explanation questions for one week.
	JobWeeklyReview JobType = "weekly_review"
	// JobQuestionStudy executes a frozen study generation or review stage.
	JobQuestionStudy JobType = "question_study"
	// JobKnowledgeEmbedding prepares a versioned content or query embedding.
	JobKnowledgeEmbedding JobType = "knowledge_embedding"
	// JobKnowledgeRerank prepares cached candidate scores after explicit consent.
	JobKnowledgeRerank JobType = "knowledge_rerank"
	// JobLearningExport assembles a local learning bundle without a model.
	JobLearningExport JobType = "learning_export"
	// JobPracticeReview 练习问题生成（K02）：从冻结转录版本生成 ReviewQuestion。
	JobPracticeReview JobType = "practice_review"
	// JobTranslate 对齐译文生成（Translation）：按 Segment 对齐翻译冻结转录版本。
	JobTranslate JobType = "translate"
)

// JobStatus 任务状态机：queued → running → succeeded | failed
type JobStatus string

const (
	// StatusQueued 任务状态：排队中。
	StatusQueued JobStatus = "queued"
	// StatusRunning 任务状态：处理中。
	StatusRunning JobStatus = "running"
	// StatusSucceeded 任务状态：成功。
	StatusSucceeded JobStatus = "succeeded"
	// StatusFailed 任务状态：失败。
	StatusFailed JobStatus = "failed"
)

// EpisodeProcessingStatus 单集处理状态：unprocessed → queued → transcribing → transcribed → analyzing → processed | failed
type EpisodeProcessingStatus string

const (
	// StatusUnprocessed 单集处理状态：未处理。
	StatusUnprocessed EpisodeProcessingStatus = "unprocessed"
	// StatusQueuedEp 单集处理状态：已入队。
	StatusQueuedEp EpisodeProcessingStatus = "queued"
	// StatusTranscribing 单集处理状态：转录中。
	StatusTranscribing EpisodeProcessingStatus = "transcribing"
	// StatusTranscribed 单集处理状态：已转录，待分析。
	StatusTranscribed EpisodeProcessingStatus = "transcribed"
	// StatusAnalyzing 单集处理状态：分析中。
	StatusAnalyzing EpisodeProcessingStatus = "analyzing"
	// StatusProcessed 单集处理状态：处理完成。
	StatusProcessed EpisodeProcessingStatus = "processed"
	// StatusFailedEp 单集处理状态：失败。
	StatusFailedEp EpisodeProcessingStatus = "failed"
)

// User 单例 Owner 凭据。实例只能被认领一次（ADR-0003）。
type User struct {
	ID           string
	Email        string
	PasswordHash string
	CreatedAt    string
}

// Podcast 播客订阅。单 Owner 实例内所有内容天然属于实例，不携带 user_id（ADR-0007）。
type Podcast struct {
	ID                       string
	FeedURL                  string
	Title                    string
	Description              string
	ImageURL                 string
	LastFetchedAt            *string
	CreatedAt                string
	IngestionPolicy          string
	IngestionIncludeKeywords string
	IngestionExcludeKeywords string
	ProcessingDepth          string // knowledge | knowledge_dj（B05；旧数据回填 knowledge）
}

// ProcessingDepth 订阅自动处理的到达层级（ADR-0024 §2）。
// 深度只影响之后入队的新意图；已排队任务使用入队时的输入快照。
const (
	// DepthKnowledge 只提取知识（转录 + 知识卡片 + 关键观点），旧自动路径默认。
	DepthKnowledge ProcessingDepth = "knowledge"
	// DepthKnowledgeDJ 知识之外自动准备 DJ（高光、解说与播放清单）。
	DepthKnowledgeDJ ProcessingDepth = "knowledge_dj"
)

// Document is a text PrimarySource whose content is its EvidenceDocument snapshot.
type Document struct {
	ID, Title, OriginKind, OriginURL, Content, ContentSHA256 string
	SeriesID                                                 string
	Version                                                  int
	ProductionUse                                            string
	ModelDataPolicy                                          ModelDataPolicy
	ArchivedAt                                               *string
	CreatedAt, UpdatedAt                                     string
}

// DocumentSegment is a stable paragraph-position anchor inside an immutable EvidenceDocument.
type DocumentSegment struct {
	ID       string
	Position int
	Text     string
}

// ProcessingDepth 决定订阅自动处理到达的产物层级（B05 / ADR-0024 §2）。
type ProcessingDepth string

// IngestionPolicy decides how newly discovered Podcast episodes enter processing.
type IngestionPolicy string

const (
	// IngestionManual only discovers candidates.
	IngestionManual IngestionPolicy = "manual"
	// IngestionAllNew automatically queues every newly discovered episode.
	IngestionAllNew IngestionPolicy = "all_new"
	// IngestionFiltered automatically processes new episodes matching the Podcast's include/exclude keywords.
	IngestionFiltered IngestionPolicy = "filtered"
)

// ShownotesChapter 表示从 RSS 章节 JSON 或节目简介时间轴提取的原厂章节锚点。
// Source 区分来源（podcast_chapters_json / shownotes），Version 保留章节 JSON 声明的版本。
// StartSeconds 与 EndSeconds 都来自节目方数据或下一章起点，不是 AI 估算。
type ShownotesChapter struct {
	Title        string   `json:"title"`
	StartSeconds float64  `json:"start_seconds"`
	EndSeconds   *float64 `json:"end_seconds,omitempty"`
	Source       string   `json:"source,omitempty"`
	Version      string   `json:"version,omitempty"`
}

// SpeakerMapping 记录经 Owner 确认的说话人实名映射（CONTEXT.md：AI 不得猜测姓名）。
type SpeakerMapping struct {
	SourceType        SourceType `json:"source_type"`
	SourceID          string     `json:"source_id"`
	TranscriptVersion int        `json:"transcript_version"`
	SpeakerLabel      string     `json:"speaker_label"`
	ConfirmedName     string     `json:"confirmed_name"`
	UpdatedAt         string     `json:"updated_at"`
}

// Episode 来自 RSS feed 的单集。可被选入队转为 Source；AudioURL 是外部链接，
// 真正持久化的是其 EvidenceAudio。ProcessingStatus 反映处理管线的阶段。
type Episode struct {
	ID               string
	PodcastID        string
	GUID             string
	Title            string
	Description      string
	AudioURL         string
	DurationSeconds  *int
	PublishedAt      *string
	Chapters         []ShownotesChapter
	ChaptersURL      string // Podcasting 2.0 <podcast:chapters> 声明的章节 JSON 地址；空表示节目未声明
	ProcessingStatus EpisodeProcessingStatus
	CreatedAt        string
}

// Upload 用户主动上传的音频文件，与 Episode 同构但来源不同。
// 原始文件先落 tempDir/uploads/<id>，转码为标准化 EvidenceAudio 后删除（ADR-0005）。
type Upload struct {
	ID               string
	OriginalFilename string
	ContentType      string
	SizeBytes        int64
	DurationSeconds  *int
	Description      string
	Author           string
	ThumbnailURL     string
	SourceURL        string
	ProcessingStatus EpisodeProcessingStatus
	CreatedAt        string
}

// UploadImportMeta 是链接导入时随音频一起保留的原始来源元数据。
// 作者、节目说明、封面与原始链接都来自外部来源本身，不是 AI 生成。
type UploadImportMeta struct {
	Description  string
	Author       string
	ThumbnailURL string
	SourceURL    string
}

// Transcript 原始转录文本与其分段 JSON 的快照（已被 ArtifactVersion 替代为持久形态，
// 仅保留给仍按扁平表读取的旧路径）。新代码应优先使用 ArtifactVersion。
type Transcript struct {
	ID           string
	SourceType   SourceType
	SourceID     string
	Language     *string
	PlainText    string
	SegmentsJSON string
	CreatedAt    string
}

// Analysis 分析结果快照（已被 ArtifactVersion 替代为持久形态）。
type Analysis struct {
	ID          string
	SourceType  SourceType
	SourceID    string
	Title       string
	Summary     string
	ContentJSON string
	CreatedAt   string
}

// EvidenceAudio 为每个 Source 长期保存、可独立播放的标准化音频（ADR-0005）。
// Citation 与播放器只依赖它，不依赖外部音频地址。
type EvidenceAudio struct {
	ID         string
	SourceType SourceType
	SourceID   string
	RelPath    string
	Format     string
	SizeBytes  int64
	SHA256     string
	Status     string // ready | missing；missing 表示元数据已写但文件缺失（恢复/迁移用）
	CreatedAt  string
	UpdatedAt  string
}

// ProcessingJob 可恢复任务队列的单条任务（ADR-0006）：SQLite 持久化、租约 + 心跳，
// 进程重启后未完成的 running 任务会被重新认领。JobType 决定处理管线（转录/分析）。
type ProcessingJob struct {
	ID           string
	SourceType   SourceType
	SourceID     string
	JobType      JobType
	Status       JobStatus
	AttemptCount int
	LastError    *string
	LeaseUntil   *string
	HeartbeatAt  *string
	// Automated identifies a task created by a podcast ingestion policy rather than an Owner action.
	// Its analysis may create KeyPoints but must not automatically create derivative media.
	Automated bool
	CreatedAt string
	UpdatedAt string
}

// JobResultState 任务结果的已知性（B02）：complete 表示结果已持久化可复用；
// unknown 表示远端可能已完成但本地没有可用结果（不承诺 exactly-once，不无限重试）。
const (
	// JobResultComplete 结果已持久化：恢复时直接复用，不重新执行。
	JobResultComplete = "complete"
	// JobResultUnknown 远端结果未知：显示"结果未知"，重试策略由任务类型决定。
	JobResultUnknown = "unknown"
)

// ProcessingJobExecution 任务的执行契约数据（B02）：意图、冻结输入、断点与结果。
// 与 ProcessingJob 分开读取，旧路径与旧任务不受影响。
type ProcessingJobExecution struct {
	IntentID           string // 幂等意图 ID；显式重新生成使用新意图
	InputSnapshotJSON  string // 入队时冻结的输入（版本、素材身份、设置）
	ConfigVersion      string // 处理配置版本
	ConfiguredProvider string
	ConfiguredModel    string
	CheckpointJSON     string // 步骤断点
	ResultJSON         string // 结果与产物身份
	ResultState        string // '' | complete | unknown
	RemoteCallStarted  bool   // 已到达远端调用边界（B02/R02-b）：失败收尾据此分类
}

// ArtifactVersion 不可变产物版本（ADR-0011）：Transcript 或 KnowledgeCard。
// 重新处理不覆盖历史版本；Source 显式指向当前采用的版本。
type ArtifactVersion struct {
	ID            string
	SourceType    SourceType
	SourceID      string
	Kind          string // transcript | knowledge_card
	Version       int
	Provider      string
	Model         string
	PromptVersion string
	JobID         string
	Payload       string // JSON（TranscriptPayload 或 KnowledgeCard）
	CreatedAt     string
}

// Purge 一次可恢复的完整删除意图（ADR-0012）。
type Purge struct {
	ID         string
	SourceType SourceType
	SourceID   string
	Status     string // pending | done
	CreatedAt  string
}

// Settings 实例级设置（单例，id=1）。ADR-0009 移除全局 active_provider：
// Groq 是默认零成本 Provider；付费 Provider 仅按单次 ProcessingJob 尝试显式授权。
type Settings struct {
	MonthlyBudgetCents *int64 // 全局单 Owner 月度预算（分）；NULL = 未配置（B04）
	AutoDailyJobLimit  *int64 // 自动处理任务单日数量上限；NULL = 不限制（B04）
	TranscriptionModel *string
	AnalysisModel      *string
	HighlightModel     *string
	QAModel            *string
	// Editorial role fields are optional overrides. A nil value inherits the
	// general analysis setting, so existing deployments keep their behavior.
	WriterModel              *string
	ScoutModel               *string
	CuratorModel             *string
	EvidenceReviewerModel    *string
	StyleEditorModel         *string
	TranscriptionProvider    *string
	AnalysisProvider         *string
	HighlightProvider        *string
	QAProvider               *string
	WriterProvider           *string
	ScoutProvider            *string
	CuratorProvider          *string
	EvidenceReviewerProvider *string
	StyleEditorProvider      *string
	GroqAPIKey               *string
	GroqBaseURL              *string
	OpenAIAPIKey             *string
	OpenAIBaseURL            *string
}

// RelationKind 显式区分一个 Segment 关联是 Citation 还是 Reference（ADR-0018 R1）。
//
// Citation：可逐字核验的强关系（CitedDerivative）。
// Reference：仅表示参考的弱关系（GeneratedDerivative），不声称忠实。
// 二者语义不同且不可互换；宿主实体类别与 RelationKind 必须配对正确，写入层校验。
type RelationKind string

const (
	// RelationCitation 可核验的强关系。
	RelationCitation RelationKind = "citation"
	// RelationReference 仅表示参考的弱关系，不声称忠实。
	RelationReference RelationKind = "reference"
)

// ModelDataPolicy 限制一个 Source 的内容可以发送给哪些 AI Provider。
// 它只约束数据流向；Owner 纳入的 Source 默认可用于学习与创作。
type ModelDataPolicy string

const (
	// ModelDataExternalAllowed 允许发送到已配置的外部 Provider。
	ModelDataExternalAllowed ModelDataPolicy = "external_allowed"
	// ModelDataApprovedProvidersOnly 仅允许发送到 Owner 明确批准的 Provider。
	ModelDataApprovedProvidersOnly ModelDataPolicy = "approved_providers_only"
	// ModelDataLocalOnly 禁止将内容发送到外部 Provider。
	ModelDataLocalOnly ModelDataPolicy = "local_only"
)

// SourcePolicy keeps legacy production_use for migration compatibility and
// the active provider data permission for one Source. ProductionUse no longer
// grants or denies creative use; Archived remains a lifecycle control.
type SourcePolicy struct {
	ProductionUse     string
	ModelDataPolicy   ModelDataPolicy
	ApprovedProviders []string
	Archived          bool
}

// EditorialProfile 一个内容品牌的长期编辑约束。
type EditorialProfile struct {
	ID                    string
	Name                  string
	TargetAudience        string
	Voice                 string
	StyleGuide            string
	SourceAttribution     string
	MonthlyBudgetCents    *int64
	PerArticleBudgetCents *int64
	CreatedAt             string
	UpdatedAt             string
}

// ModelPrice is an Owner-controlled rate in cents per million provider units.
type ModelPrice struct {
	Provider              string
	Model                 string
	InputCentsPerMillion  int64
	OutputCentsPerMillion int64
	UpdatedAt             string
}

// EditorialUsageRecord is the immutable cost/provenance ledger for one model call.
type EditorialUsageRecord struct {
	ID                 string
	EditorialProfileID string
	ArticleDraftID     *string
	TaskKind           string
	EntityType         string
	EntityID           string
	Provider           string
	Model              string
	PromptVersion      string
	InputUnits         int
	OutputUnits        int
	CostCents          int64
	RetryCount         int
	FallbackFrom       *string
	CreatedAt          string
}

// EditorialRoleFallback records the fallback provider and model a role may use when the primary routing fails.
type EditorialRoleFallback struct{ Role, Provider, Model, UpdatedAt string }

// Theme groups scoped KeyPoints across episodes into an editorially meaningful topic.
type Theme struct {
	ID                 string
	EditorialProfileID string
	Name               string
	Description        string
	Status             string // suggested | confirmed | ignored
	CreatedAt          string
	UpdatedAt          string
}

// ThemeKeyPoint records the explicit relationship between a theme and one KeyPoint.
type ThemeKeyPoint struct {
	ThemeID      string
	KeyPointID   string
	Relationship string // supports | complements | conflicts
	CreatedAt    string
}

// ArticleProposal 是 Scout 为某个 EditorialProfile 发现的候选选题。
type ArticleProposal struct {
	ID                 string
	EditorialProfileID string
	Kind               string // fresh | evergreen | follow_up | deep_read
	Status             string // proposed | accepted | parked | rejected | merged
	Title              string
	Thesis             string
	Audience           string
	Rationale          string
	CandidateKeyPoints string // JSON array
	Provider           *string
	Model              *string
	PromptVersion      *string
	CostCents          *int64
	CreatedAt          string
	UpdatedAt          string
}

// ArticleBrief 是 Owner 审核后才可进入写作的选材和结构契约。
type ArticleBrief struct {
	ID           string
	ProposalID   string
	Status       string // draft | confirmed | superseded
	Thesis       string
	Audience     string
	Outline      string
	MaterialPlan string // JSON
	ConflictPlan string // JSON
	Style        string
	TargetLength *int
	ConfirmedAt  *string
	CreatedAt    string
	UpdatedAt    string
}

// ArticleDraft 是持续编辑对象，当前版本由 CurrentRevisionID 指向。
type ArticleDraft struct {
	ID                 string
	EditorialProfileID string
	BriefID            string
	Title              string
	CurrentRevisionID  *string
	Status             string // drafting | reviewing | ready | blocked | archived
	CreatedAt          string
	UpdatedAt          string
}

// ArticleRevision 是一篇文章某时刻的不可变内容快照。
type ArticleRevision struct {
	ID                         string
	DraftID                    string
	OriginJobID                string
	Version                    int
	Title                      string
	Markdown                   string
	Origin                     string // writer | evidence_reviewer | style_editor | owner | ai_edit
	Provider                   *string
	Model                      *string
	PromptVersion              *string
	CostCents                  *int64
	EvidenceInvalidatedAt      *string
	EvidenceInvalidationReason *string
	CreatedAt                  string
}

// EvidenceMapKind 表示文章表达和素材之间的语义关系。
type EvidenceMapKind string

const (
	// EvidenceQuoted 逐字引语，必须精确匹配原文。
	EvidenceQuoted EvidenceMapKind = "quoted"
	// EvidenceParaphrased 忠实转述一个 KeyPoint。
	EvidenceParaphrased EvidenceMapKind = "paraphrased"
	// EvidenceSynthesized 基于多个 KeyPoint 的生成性综合。
	EvidenceSynthesized EvidenceMapKind = "synthesized"
	// EvidenceRhetorical 不含事实主张的修辞内容。
	EvidenceRhetorical EvidenceMapKind = "rhetorical"
)

// EvidenceMap 将一个 ArticleRevision 中的表达与其 KeyPoint 依据关联。
type EvidenceMap struct {
	ID          string
	RevisionID  string
	Kind        EvidenceMapKind
	Excerpt     string
	KeyPointIDs string // JSON array
	CreatedAt   string
}

// ArticleReview 是某个 Revision 的独立审校结果。
type ArticleReview struct {
	ID            string
	RevisionID    string
	Kind          string // evidence | style
	Status        string // passed | failed（advisory 仅历史行兼容读取）
	IssuesJSON    string
	Provider      *string
	Model         *string
	PromptVersion *string
	CostCents     *int64
	CreatedAt     string
	OriginJobID   string // R20：产生该审校的持久任务（durable 路径非空）
}

// EditorialFeedback 是 Owner 对内容生产对象的显式编辑判断。
type EditorialFeedback struct {
	ID                 string
	EditorialProfileID string
	EntityType         string
	EntityID           string
	Action             string
	Reason             string
	DetailsJSON        string
	CreatedAt          string
}

// KeyPointOrigin identifies whether a KeyPoint was generated or curated by the Owner.
type KeyPointOrigin string

const (
	// KeyPointAutomatic is generated from a KnowledgeCard.
	KeyPointAutomatic KeyPointOrigin = "automatic"
	// KeyPointManual is selected and written directly by the Owner.
	KeyPointManual KeyPointOrigin = "manual"
	// KeyPointEdited is an Owner-edited derivative of an automatic KeyPoint.
	KeyPointEdited KeyPointOrigin = "edited"
)

// KeyPointProductionStatus tracks a reusable idea through the content-production inbox.
type KeyPointProductionStatus string

const (
	// KeyPointInbox has not yet been curated for production.
	KeyPointInbox KeyPointProductionStatus = "inbox"
	// KeyPointShortlisted is suitable for a future proposal.
	KeyPointShortlisted KeyPointProductionStatus = "shortlisted"
	// KeyPointUsed has participated in an article workflow.
	KeyPointUsed KeyPointProductionStatus = "used"
	// KeyPointDismissed is intentionally excluded from content production.
	KeyPointDismissed KeyPointProductionStatus = "dismissed"
)

// ReviewQuestion 来源中的一个可自我检验问题（K02 学习实践）。
// 问题挂 Citation（引用真实 Segment，可核验），提示挂 Reference（AI 生成、非原文）。
type ReviewQuestion struct {
	ID                string
	SourceType        SourceType
	SourceID          string
	SourceTitle       string
	TranscriptVersion int
	Prompt            string
	AnswerHint        string
	Citations         []string
	TimeStart         float64
	TimeEnd           float64
	Provider          string
	Model             string
	JobID             string
	CreatedAt         string
}

// HighlightClip 高光片段在源音频中的真实音频区间（程序计算，AI 不自估）。
// 音频按源音频 sha256 命名并缓存：同一区间的第二次请求不再调用 ffmpeg。
type HighlightClip struct {
	ID          string
	AudioSHA256 string
	Start       float64
	End         float64
	Format      string
	RelPath     string
	Bytes       int64
	Status      string
	CreatedAt   string
}

// SegmentTranslation 一段原文的对齐译文（Translation，CitedDerivative）。
// 它不覆盖原语言 Transcript，按转录版本与目标语言独立存在；直接引语必须以
// “译文”身份使用，不能冒充原话。
type SegmentTranslation struct {
	SourceType        SourceType
	SourceID          string
	TranscriptVersion int
	TargetLanguage    string
	SegmentID         string
	Text              string
	Provider          string
	Model             string
	JobID             string
	CreatedAt         string
}

// UsageReceipt 一次远端模型调用的记账身份（B03）。
// ReceiptID 唯一：同一调用的重复写入不重复累计；CostKnown=false 表示价格未知
// （estimated_cost 记 NULL，不显示为免费）；本地 TTS 等确定零成本写 CostCents=0。
type UsageReceipt struct {
	ReceiptID   string
	AttemptID   string // 任务 attempt 身份（jobID + attempt）
	Operation   string
	Provider    string
	Model       string // 实际模型；未知为空字符串
	InputUnits  int
	OutputUnits int
	CostCents   int64
	CostKnown   bool
}

// BudgetReservation 任务级预算在途预估（B04/B02）。
// 一 job 至多一行（UNIQUE(job_id)）；held 与 pending_remote 计入月度占用；
// 结算以实际费用替换；释放区分是否已发生远端调用。
type BudgetReservation struct {
	ID                 string
	JobID              string
	Operation          string
	EstimatedCostCents int64
	Status             string // held | pending_remote | settled | released_no_call | released_unknown
	Reason             string
	ActualCostCents    *int64
	CreatedAt          string
	SettledAt          *string
}

// 预算预留状态（一 job 一行，状态单向转移）。
const (
	BudgetHeld = "held"
	// BudgetPendingRemote 远端调用已发出但结果未知：预估继续计入月度占用，
	// 不假定未知调用免费；事后以实际 receipt 结算或 Owner 显式释放。
	BudgetPendingRemote   = "pending_remote"
	BudgetSettled         = "settled"
	BudgetReleasedNoCall  = "released_no_call"
	BudgetReleasedUnknown = "released_unknown"
)

// KeypointQualityDecision 重点质量判定结论（K02）。
const (
	// KPQualityReady 程序检查与独立判定均通过：可作为 ready 依据。
	KPQualityReady = "ready"
	// KPQualityNeedsReview 不确定或证据不足：保留 needs_review，正常阅读仍可用。
	KPQualityNeedsReview = "needs_review"
	// KPQualityInvalid 程序检查直接不通过（空内容、引用不存在、明显重复）。
	KPQualityInvalid = "invalid"
)

// KeypointQualityResult 一次重点质量判定的可解释结果（K02）。
type KeypointQualityResult struct {
	ID                 string
	KeyPointID         string
	SourceType         SourceType
	SourceID           string
	CardVersion        int
	ContentFingerprint string
	Decision           string
	Reasons            []string
	InputSnapshotJSON  string // 判定依据：引用 Segment 原文等
	Provider           string
	Model              string
	JobID              string
	CreatedAt          string
}
