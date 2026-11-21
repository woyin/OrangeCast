package provider

import "context"

// Segment 转录时间戳段，带稳定标识（ADR-0008）。
// Citation 必须引用 Segment.ID，时间范围由程序从 Segment 解析，不能由 AI 估算。
type Segment struct {
	ID    string  `json:"id"`
	Start float64 `json:"start"` // 秒
	End   float64 `json:"end"`
	Text  string  `json:"text"`
	// Speaker 是转录服务给出的说话人标签（如 "SPEAKER_00"）。只透传服务返回的值，
	// 不由本程序推断；服务不支持说话人分离时为空，序列化时省略以保持既有载荷与哈希不变。
	Speaker string `json:"speaker,omitempty"`
	// SourceIDs 只在派生视图（合并碎片后的 MergedSegments）中出现，列出该段覆盖的
	// 原始 Segment ID。原始 Transcript 的 Segment 不带此字段，其身份不被改写。
	SourceIDs []string `json:"source_ids,omitempty"`
}

// TranscriptResult 转录输出：纯文本 + 分段（调用方负责分配稳定 Segment.ID）。
// Segments 保持供应商返回的原样分段（证据身份）；MergedSegments 是可选派生视图，
// 只把 Whisper 式碎片句合并成自然句，并通过 SourceIDs 指回原始分段。
type TranscriptResult struct {
	Language string    `json:"language"`
	Text     string    `json:"text"`
	Segments []Segment `json:"segments"`
	// MergedSegments 碎片合并后的派生分段（不替换 Segments，重跑与既有历史仍可读）。
	MergedSegments []Segment `json:"merged_segments,omitempty"`
	// Model 是响应报告的实际转录模型（B03）；Provider 未报告时为空，不得冒充配置值。
	Model string `json:"-"`
	// Usage 是响应报告的实际计量单位；未知保持零值，由调用方记为未知而非免费。
	Usage TaskUsage `json:"-"`
}

// CitedText 带 Citation 的文本（摘要等）。
type CitedText struct {
	Text      string   `json:"text"`
	Citations []string `json:"citations"` // Segment ID 列表
}

// KeyPoint 带 Citation 的要点。
type KeyPoint struct {
	Content     string   `json:"content"`
	Description string   `json:"description"`
	Citations   []string `json:"citations"`
}

// Chapter 带 Citation 的章节。时间范围由程序从被引用 Segment 解析。
type Chapter struct {
	Title     string   `json:"title"`
	Gist      string   `json:"gist"`
	Citations []string `json:"citations"`
}

// Quote 带 Citation 的金句。金句文本必须逐字来自被引用 Segment（程序校验）。
type Quote struct {
	Text      string   `json:"text"`
	Citations []string `json:"citations"`
}

// Mention 带 Citation 的提及物（书籍、人物、工具、概念等）。
type Mention struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind,omitempty"`
	Note      string   `json:"note,omitempty"`
	Citations []string `json:"citations"`
}

// KnowledgeCard AI 分析的结构化产物（Evidence-first，ADR-0008）。
// 所有内容项都携带 Citation；无 Citation 的项在保存前被校验/省略/拒绝。
type KnowledgeCard struct {
	Title              string     `json:"title"`
	Summary            CitedText  `json:"summary"`
	KeyPoints          []KeyPoint `json:"keyPoints"`
	Chapters           []Chapter  `json:"chapters"`
	Quotes             []Quote    `json:"quotes"`
	Mentions           []Mention  `json:"mentions,omitempty"`
	Tags               []string   `json:"tags"`
	SuggestedQuestions []string   `json:"suggestedQuestions"`
}

// QAResult 问答输出。引用来自实际检索到的 Segment（Phase 7 收紧：无可靠 Citation 时拒答）。
type QAResult struct {
	Answer  string   `json:"answer"`
	Sources []Source `json:"sources"`
}

// Source 引用来源（转录片段 + 时间戳）。
type Source struct {
	SegmentID string  `json:"segmentId,omitempty"`
	Content   string  `json:"content"`
	Start     float64 `json:"start"`
	End       float64 `json:"end"`
}

// TranscriptionProvider 音频转录接口。
type TranscriptionProvider interface {
	Transcribe(filePath string) (*TranscriptResult, error)
	Name() string
}

// AnalysisProvider 内容分析接口，生成 KnowledgeCard。
// segments 提供稳定 Segment.ID，模型必须用 ID 表达 Citation（不能自行估算时间戳）。
type AnalysisProvider interface {
	Analyze(transcript string, segments []Segment) (*AnalyzeResult, error)
	Name() string
}

// QAProvider 单期问答接口（RAG：基于检索到的片段回答并返回引用）。
type QAProvider interface {
	Answer(question string, segments []Segment) (*QAResult, error)
	Name() string
}

// ArticleMaterial is one approved KeyPoint available to the Writer. It carries no model-only facts.
type ArticleMaterial struct {
	SourceType  string   `json:"sourceType,omitempty"`
	CardVersion int      `json:"cardVersion,omitempty"`
	KeyPointID  string   `json:"keyPointId"`
	SourceID    string   `json:"sourceId"`
	SourceTitle string   `json:"sourceTitle"`
	Content     string   `json:"content"`
	Description string   `json:"description"`
	Citations   []string `json:"citations"`
}

// ArticleWritingRequest is the confirmed Brief plus its explicitly selected evidence material.
type ArticleWritingRequest struct {
	Title             string            `json:"title"`
	Thesis            string            `json:"thesis"`
	Audience          string            `json:"audience"`
	Outline           string            `json:"outline"`
	Style             string            `json:"style"`
	TargetLength      *int              `json:"targetLength,omitempty"`
	SourceAttribution string            `json:"sourceAttribution"`
	Materials         []ArticleMaterial `json:"materials"`
	ExistingMarkdown  string            `json:"existingMarkdown,omitempty"`
	RevisionFeedback  []string          `json:"revisionFeedback,omitempty"`
}

// ArticleEvidence maps one generated excerpt to approved KeyPoint IDs.
type ArticleEvidence struct {
	Kind        string   `json:"kind"`
	Excerpt     string   `json:"excerpt"`
	KeyPointIDs []string `json:"keyPointIds"`
}

// ArticleWritingResult contains a Markdown draft and its required semantic evidence map.
type ArticleWritingResult struct {
	Title        string            `json:"title"`
	Markdown     string            `json:"markdown"`
	EvidenceMaps []ArticleEvidence `json:"evidenceMaps"`
	Usage        TaskUsage         `json:"-"`
}

// TaskUsage is provider-reported usage for one paid editorial operation.
type TaskUsage struct {
	InputUnits   int
	OutputUnits  int
	RetryCount   int
	FallbackFrom string
}

// ArticleWriterProvider creates one evidence-mapped article from an Owner-confirmed brief.
type ArticleWriterProvider interface {
	WriteArticle(ctx context.Context, request ArticleWritingRequest) (*ArticleWritingResult, error)
	Name() string
}

// ScoutMode identifies the editorial breadth required for one brainstorming run.
const (
	ScoutModeCrossEpisode = "cross_episode"
	ScoutModeDeepRead     = "deep_read"
)

// ScoutTheme is a confirmed editorial topic with only its scoped, usable evidence material.
type ScoutTheme struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Materials   []ArticleMaterial `json:"materials"`
}

// ScoutHistoricalWork 精确作品历史的一条紧凑投影（R15）：用于重复检查与新价值
// 论证，不作为候选材料来源（候选只能引用 KeyPoint 材料）。
type ScoutHistoricalWork struct {
	Title     string `json:"title"`
	CoreClaim string `json:"coreClaim"`
	Status    string `json:"status"`
}

// ScoutRequest supplies a profile's confirmed themes to the topic-discovery role.
type ScoutRequest struct {
	Audience        string                `json:"audience"`
	Voice           string                `json:"voice"`
	Mode            string                `json:"mode,omitempty"`
	SourceID        string                `json:"sourceId,omitempty"`
	ProposalCount   int                   `json:"proposalCount,omitempty"`
	Themes          []ScoutTheme          `json:"themes"`
	HistoricalWorks []ScoutHistoricalWork `json:"historicalWorks,omitempty"` // R15：有界作品历史
}

// ScoutProposal is a candidate topic that remains proposed until the Owner accepts it.
type ScoutProposal struct {
	Kind                 string   `json:"kind"`
	Title                string   `json:"title"`
	Thesis               string   `json:"thesis"`
	Audience             string   `json:"audience"`
	Rationale            string   `json:"rationale"`
	CandidateKeyPointIDs []string `json:"candidateKeyPointIds"`
}

// ScoutResult is deliberately separate from persisted ArticleProposal to validate generated material IDs first.
type ScoutResult struct {
	Proposals []ScoutProposal `json:"proposals"`
	Usage     TaskUsage       `json:"-"`
}

// ScoutProvider discovers candidate articles from confirmed cross-episode themes.
type ScoutProvider interface {
	Scout(ctx context.Context, request ScoutRequest) (*ScoutResult, error)
	Name() string
}

// CuratorRequest carries an accepted proposal and its candidate materials into brief curation.
type CuratorRequest struct {
	Title     string            `json:"title"`
	Thesis    string            `json:"thesis"`
	Audience  string            `json:"audience"`
	Voice     string            `json:"voice"`
	Materials []ArticleMaterial `json:"materials"`
}

// CuratorResult is the Owner-reviewable brief draft produced by a CuratorProvider.
type CuratorResult struct {
	Thesis              string    `json:"thesis"`
	ClaimType           string    `json:"claimType,omitempty"`
	Audience            string    `json:"audience"`
	Outline             string    `json:"outline"`
	SelectedKeyPointIDs []string  `json:"selectedKeyPointIds"`
	RejectedKeyPointIDs []string  `json:"rejectedKeyPointIds"`
	ConflictPlan        []string  `json:"conflictPlan"`
	UnresolvedQuestions []string  `json:"unresolvedQuestions,omitempty"`
	Notes               string    `json:"notes,omitempty"`
	Style               string    `json:"style"`
	TargetLength        *int      `json:"targetLength,omitempty"`
	Usage               TaskUsage `json:"-"`
}

// CuratorProvider generates ArticleBrief drafts from accepted proposals.
type CuratorProvider interface {
	Curate(ctx context.Context, request CuratorRequest) (*CuratorResult, error)
	Name() string
}

// EvidenceReviewItem is one semantic claim and its approved source material.
type EvidenceReviewItem struct {
	Kind      string            `json:"kind"`
	Excerpt   string            `json:"excerpt"`
	Materials []ArticleMaterial `json:"materials"`
}

// EvidenceReviewRequest is an exact revision with resolved evidence mappings.
type EvidenceReviewRequest struct {
	Title    string               `json:"title"`
	Markdown string               `json:"markdown"`
	Items    []EvidenceReviewItem `json:"items"`
}

// EvidenceReviewResult is an independent evidence-gate decision for one immutable revision.
type EvidenceReviewResult struct {
	Status string    `json:"status"`
	Issues []string  `json:"issues"`
	Usage  TaskUsage `json:"-"`
}

// EvidenceReviewerProvider reviews mappings independently of Writer.
type EvidenceReviewerProvider interface {
	ReviewEvidence(ctx context.Context, request EvidenceReviewRequest) (*EvidenceReviewResult, error)
	Name() string
}

// StyleReviewRequest contains only profile constraints and an exact revision; it carries no evidence decision.
type StyleReviewRequest struct {
	Title          string `json:"title"`
	Markdown       string `json:"markdown"`
	TargetAudience string `json:"targetAudience"`
	Voice          string `json:"voice"`
	StyleGuide     string `json:"styleGuide"`
	TargetLength   *int   `json:"targetLength,omitempty"`
}

// StyleReviewResult offers non-blocking style findings for one revision.
type StyleReviewResult struct {
	Status string    `json:"status"`
	Issues []string  `json:"issues"`
	Usage  TaskUsage `json:"-"`
}

// StyleEditorProvider independently reviews style without making evidence assertions.
type StyleEditorProvider interface {
	ReviewStyle(ctx context.Context, request StyleReviewRequest) (*StyleReviewResult, error)
	Name() string
}

// ProviderBundle 一个 provider 的全套实现。
type ProviderBundle struct {
	KnowledgeArticle KnowledgeArticleProvider
	Transcription    TranscriptionProvider
	Analysis         AnalysisProvider
	QA               QAProvider
	Writer           ArticleWriterProvider
	Scout            ScoutProvider
	Curator          CuratorProvider
	EvidenceReviewer EvidenceReviewerProvider
	ClaimReviewer    ClaimReviewProvider
	StyleEditor      StyleEditorProvider
	Highlight        HighlightProvider
	Paraphrase       ParaphraseProvider
	StudyChat        StudyChatProvider
	RefChecker       ReferenceChecker
	Narration        NarrationProvider
	DigestWriter     DigestWriterProvider
	DigestSearch     SourceSearchProvider
	DigestRewriter   DigestRewriteProvider
	PracticeReview   PracticeReviewProvider
	Translation      TranslationProvider
}

// PracticeItem 来源中的一个可自我检验问题（K02 学习实践：ReviewQuestion）。
// SourceClaim 属于来源事实层（带 Citation，可核验）；AnswerHint 是 AI 重新组织的
// 提示（GeneratedDerivative，挂 Reference，非原文）。二者不得互换。
type PracticeItem struct {
	Question   string   `json:"question"`
	Citations  []string `json:"citations"`
	AnswerHint string   `json:"answerHint"`
}

// PracticeSet 一次生成的练习问题集合（ReviewQuestion 的生成形态）。
type PracticeSet struct {
	Items []PracticeItem `json:"items"`
	// Model/Usage 运行期字段（不进入持久化 payload）：实际模型与调用计量。
	Model string    `json:"-"`
	Usage TaskUsage `json:"-"`
}

// PracticeReviewProvider 从冻结的转录片段生成可自我检验的问题与提示（K02）。
// 问题必须基于真实片段（Citation 由程序解析），提示是 AI 生成、非原文（Reference）。
type PracticeReviewProvider interface {
	ReviewQuestions(segments []Segment, limit int) (*PracticeSet, error)
	Name() string
}

// Highlight AI 判断的"最值得听"的连续音频区间（ADR-0016）。
// Citation 是一组 Segment ID 的集合，程序取 min(start)–max(end) 算时间范围。
type Highlight struct {
	ID        string   `json:"id"`        // 稳定 ID（Citation 集合的 hash，刷新后保持关联 Gist/Narration，ADR-0019）
	Gist      string   `json:"gist"`      // AI 生成的"为什么这段值得听"说明（非逐字原文）
	Citations []string `json:"citations"` // Segment ID 列表
}

// HighlightSet 一个 Source 的全部高光片段。
type HighlightSet struct {
	Highlights []Highlight `json:"highlights"`
	// Model/Usage 运行期字段（不进入持久化 payload）：实际模型与调用计量（B03）。
	Model string    `json:"-"`
	Usage TaskUsage `json:"-"`
}

// AnalyzeResult 分析产物与实际调用身份（B03）。
type AnalyzeResult struct {
	Card *KnowledgeCard
	// Model 是响应报告的实际模型（多窗路径取窗口响应报告值）；未知为空。
	Model string
	// Usage 是全部窗口调用的计量合计。
	Usage TaskUsage
}

// ParaphraseResult 复述讲解输出（GeneratedDerivative，ADR-0018）。
// Text 是 AI 重新组织的讲解（非逐字原文），允许类比/举例/拆解。
// ReferenceSegmentIDs 是它所参考的 Segment ID（由调用方传入，AI 不可自行编造时间）。
type ParaphraseResult struct {
	Text                string   `json:"text"`
	ReferenceSegmentIDs []string `json:"referenceSegmentIds"`
}

// ParaphraseProvider 复述讲解接口（GeneratedDerivative，ADR-0018 R2）。
// 基于给定参考 Segment 重讲 Owner 未理解的部分；输出明确标注为 AI 生成、非原文。
// 它不挂 Citation、不要求逐字忠实——与 EvidenceQA（CitedDerivative）形成对照。
type ParaphraseProvider interface {
	Paraphrase(question string, referenceSegments []Segment) (*ParaphraseResult, error)
	Name() string
}

// StudyChatMessage 一轮学习对话的消息（GeneratedDerivative，ADR-0018）。
type StudyChatMessage struct {
	Role                string   `json:"role"` // user | assistant
	Content             string   `json:"content"`
	ReferenceSegmentIDs []string `json:"referenceSegmentIds,omitempty"` // assistant 回答所参考的 Segment（Reference，非 Citation）
	Suppressed          bool     `json:"suppressed,omitempty"`          // 因 ReferenceCheck 失败被抑制时为 true（仅内部记录，不呈现）
}

// StudyChatResult 学习对话一轮的输出。
type StudyChatResult struct {
	Answer            *StudyChatMessage // 生成的回答；ScopeTethered 或 ReferenceCheck 失败时为 nil
	ScopeFeedback     string            // 硬约束一失败（无法关联任何 Segment）的可见反馈；非空表示不生成
	ReferenceRejected bool              // 硬约束二失败（ReferenceCheck 判定主题不锚定）的可见反馈
}

// StudyChatProvider 学习对话接口（GeneratedDerivative，ADR-0018 R3）。
// 输入：Owner 问题 + 历史 + 当前 Source 可检索的 Segment；模型自选参考 Segment 并生成回答。
// 调用方负责硬约束一（无 Reference 不生成）与硬约束二（ReferenceCheck）。
type StudyChatProvider interface {
	StudyChatAnswer(question string, history []StudyChatMessage, candidates []Segment) (*StudyChatResult, error)
	Name() string
}

// ReferenceCheckResult 主题锚定校验结果（ADR-0018 R3 硬约束二）。
type ReferenceCheckResult struct {
	Related bool   // 回答主题是否扎根于 Reference 段所讨论内容
	Reason  string // 可选说明
}

// ReferenceChecker 主题锚定校验器接口（独立步骤，不参与生成）。
// 输入三元组（问题 + 回答 + Reference 段文本），只判相关、不判逐字忠实。
type ReferenceChecker interface {
	CheckReference(question, answer string, referenceSegments []Segment) (ReferenceCheckResult, error)
	Name() string
}

// NarrationResult 一次 TTS 合成的结果（ADR-0019）。
type NarrationResult struct {
	AudioPath       string  // 合成出的 wav 文件绝对路径
	DurationSeconds float64 // 合成音频时长
	CharCount       int     // 合成文本的字符数
	Voice           string  // 实际使用的音色标识
	Model           string  // 引擎+模型标识
}

// NarrationProvider 将文字合成为解说音轨（GeneratedDerivative 的音频形态，ADR-0019）。
// 默认实现是自托管的免费 TTS（Kokoro CLI），付费 TTS 作为可选实现（按 ADR-0009 单次授权）。
// Narration 永不读可核验内容（Summary/KeyPoint/Quote），只读 GeneratedDerivative（Gist）。
type NarrationProvider interface {
	// Synthesize 将 text 合成为 wav，写入 outPath（调用方提供，确保目录存在）。
	// voice 为空时用 Provider 默认音色。返回合成结果含时长/字符数。
	Synthesize(text, voice, outPath string) (*NarrationResult, error)
	// Available 探测引擎是否可用（如 kokoro 二进制是否安装）；不可用时 worker 跳过合成、不阻塞。
	Available() bool
	Name() string
}

// ConfigurableProvider 可按外部配置指定模型名（ADR-0009 扩展：每任务配 Provider+Model）。
type ConfigurableProvider interface {
	// WithModel 返回一个使用指定模型名的新实例（不修改原实例）。
	WithModel(model string) interface{}
}

// EffectiveModel 返回预算核算应针对的生效模型（B04）：
// 配置了模型用配置值；未配置时用 Provider 对该阶段的官方默认——
// 预算检查必须针对将要实际调用的模型，而不是把空配置当作不可知。
func EffectiveModel(providerName, configuredModel, stage string) string {
	if configuredModel != "" {
		return configuredModel
	}
	switch providerName {
	case "openai":
		if stage == "transcribe" {
			return openaiTranscribeModel
		}
		return openaiAnalysisModel
	default:
		if stage == "transcribe" {
			return groqTranscribeModel
		}
		return groqAnalysisModel
	}
}
