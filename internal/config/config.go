// Package config 负责应用配置的加载与统一数据目录布局（ADR-0010）。
//
// 配置从环境变量读取（见 README「配置」表）：SESSION_SECRET / GROQ_API_KEY /
// PORT / DATA_DIR / PUBLIC_URL / TRUSTED_PROXIES 等。DATA_DIR 是唯一数据根目录，
// DB / evidence / tmp / backups / narrations 全部落在其下（可通过 DB_PATH/TEMP_DIR/
// NARRATION_DIR 覆盖）。EnsureDirs 在启动与备份/恢复前创建目录树。
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config 应用配置，从环境变量读取。
type Config struct {
	RerankBaseURL, RerankAPIKey, RerankModel string
	EmbeddingBaseURL                         string
	EmbeddingAPIKey                          string
	EmbeddingModel                           string
	EmbeddingDimensions                      int
	EmbeddingProfile                         string
	VoiceDir                                 string
	VoiceASRProvider                         string
	VoiceASRModel                            string
	VoiceASRBaseURL                          string
	VoiceASRAPIKey                           string
	Port                                     string
	DBPath                                   string
	SessionSecret                            string
	TempDir                                  string // 临时文件目录（下载/转码中间产物）
	GroqAPIKey                               string
	OpenAIAPIKey                             string
	PodBaseURL                               string // 自动知识文章的独立 OpenAI 兼容文本连接。
	PodAPIKey                                string
	PodReviewModel                           string
	PodModel                                 string
	PodDiscoveryModel                        string
	PodSelectionModel                        string
	PodWriteModel                            string
	PodQuestionStudyModel                    string
	PodQuestionStudyReviewModel              string
	PodLearningReviewModel                   string
	PublicURL                                string   // 站点公开 URL（Secure Cookie 判定 + 绝对链接）
	TrustedProxies                           []string // 受信任反向代理 CIDR（仅这些来源的转发头被信任）
	DataDir                                  string   // 统一数据目录（ADR-0010）：DB + evidence + tmp + backups
	EvidenceDir                              string   // 持久 EvidenceAudio 目录（DATA_DIR/evidence）
	BackupDir                                string   // 备份输出目录（DATA_DIR/backups）
	NarrationDir                             string   // Narration 解说音轨目录（DATA_DIR/narrations，ADR-0019）
	ClipDir                                  string   // 高光片段音频目录（DATA_DIR/clips，按源音频 sha256 缓存）
	TTSAPIKey                                string   // Gemini TTS 的 API key（TTS_API_KEY；为空则解说音轨不可用）
	TTSModel                                 string   // Gemini TTS 模型（TTS_MODEL，例如 gemini-3.8-flash-lite-tts）
	TTSVoice                                 string   // 默认音色（TTS_VOICE，默认 Kore）
	TTSStyle                                 string   // 朗读风格（TTS_STYLE，可选）
	TTSBaseURL                               string   // 端点（TTS_BASE_URL，默认 generativelanguage.googleapis.com）
	TTSTimeoutSeconds                        int      // 单次合成超时秒数（TTS_TIMEOUT_SECONDS，默认 120）
	TTSMaxChars                              int      // 单次请求字符预算（TTS_MAX_CHARS，默认 600）
	TTSCallsPerSource                        int      // 每个来源允许的 TTS 调用次数（TTS_MAX_CALLS_PER_SOURCE，默认 1）
	NotifyWebhookURL                         string   // 处理完成时 POST JSON 的 Webhook（可选）
	TelegramBotToken, TelegramChatID         string   // 处理完成时发 Telegram 消息（两项都填才启用）
	ReadwiseToken                            string   // Readwise API token（空则不显示“推送到 Readwise”）
	ObsidianExportDir                        string   // Obsidian vault 内的导出目录（空则不显示“写入 Obsidian”）
	NotionToken                              string   // Notion Integration Secret（与 NotionDatabaseID 同填启用推送）
	NotionDatabaseID                         string   // Notion 目标数据库 ID
	YtDlpBinary                              string   // yt-dlp 路径（链接导入 YouTube/小宇宙等，默认 PATH 查找）
}

// Load 从环境变量加载配置。缺失关键项返回错误（生产不静默回退）。
func Load() (*Config, error) {
	c := &Config{
		RerankBaseURL: strings.TrimRight(strings.TrimSpace(os.Getenv("LEARNING_RERANK_BASE_URL")), "/"), RerankAPIKey: strings.TrimSpace(os.Getenv("LEARNING_RERANK_API_KEY")), RerankModel: strings.TrimSpace(os.Getenv("LEARNING_RERANK_MODEL")),
		EmbeddingBaseURL:            strings.TrimRight(strings.TrimSpace(os.Getenv("LEARNING_EMBEDDING_BASE_URL")), "/"),
		EmbeddingAPIKey:             strings.TrimSpace(os.Getenv("LEARNING_EMBEDDING_API_KEY")),
		EmbeddingModel:              strings.TrimSpace(os.Getenv("LEARNING_EMBEDDING_MODEL")),
		EmbeddingProfile:            strings.TrimSpace(os.Getenv("LEARNING_EMBEDDING_PROFILE")),
		VoiceASRProvider:            strings.TrimSpace(os.Getenv("VOICE_ASR_PROVIDER")),
		VoiceASRModel:               strings.TrimSpace(os.Getenv("VOICE_ASR_MODEL")),
		VoiceASRBaseURL:             strings.TrimRight(strings.TrimSpace(os.Getenv("VOICE_ASR_BASE_URL")), "/"),
		VoiceASRAPIKey:              strings.TrimSpace(os.Getenv("VOICE_ASR_API_KEY")),
		Port:                        envOrDefault("PORT", "8080"),
		SessionSecret:               os.Getenv("SESSION_SECRET"),
		GroqAPIKey:                  os.Getenv("GROQ_API_KEY"),
		OpenAIAPIKey:                os.Getenv("OPENAI_API_KEY"),
		PodBaseURL:                  strings.TrimRight(strings.TrimSpace(os.Getenv("POD_BASE_URL")), "/"),
		PodAPIKey:                   strings.TrimSpace(os.Getenv("POD_API_KEY")),
		PodModel:                    strings.TrimSpace(os.Getenv("POD_MODEL")),
		PodReviewModel:              strings.TrimSpace(os.Getenv("POD_REVIEW_MODEL")),
		PodDiscoveryModel:           strings.TrimSpace(os.Getenv("POD_DISCOVERY_MODEL")),
		PodSelectionModel:           strings.TrimSpace(os.Getenv("POD_SELECTION_MODEL")),
		PodWriteModel:               strings.TrimSpace(os.Getenv("POD_WRITE_MODEL")),
		PodLearningReviewModel:      strings.TrimSpace(os.Getenv("POD_LEARNING_REVIEW_MODEL")),
		PodQuestionStudyModel:       strings.TrimSpace(os.Getenv("POD_QUESTION_STUDY_MODEL")),
		PodQuestionStudyReviewModel: strings.TrimSpace(os.Getenv("POD_QUESTION_STUDY_REVIEW_MODEL")),
		PublicURL:                   envOrDefault("PUBLIC_URL", envOrDefault("BASE_URL", "http://localhost:8080")),
	}
	// 统一数据目录（ADR-0010）：DB/evidence/tmp/backups 全部落在 DATA_DIR 之下。
	c.DataDir = envOrDefault("DATA_DIR", envOrDefault("DB_PATH_DIR", "./data"))
	// 兼容旧 DB_PATH / TEMP_DIR 环境变量：未显式设置时使用 DATA_DIR 布局。
	c.DBPath = envOrDefault("DB_PATH", filepath.Join(c.DataDir, "cloudwisepod.db"))
	c.TempDir = envOrDefault("TEMP_DIR", filepath.Join(c.DataDir, "tmp"))
	c.EvidenceDir = filepath.Join(c.DataDir, "evidence")
	c.VoiceDir = filepath.Join(c.DataDir, "voice-notes")
	c.BackupDir = filepath.Join(c.DataDir, "backups")
	c.NarrationDir = envOrDefault("NARRATION_DIR", filepath.Join(c.DataDir, "narrations"))
	c.ClipDir = envOrDefault("CLIP_DIR", filepath.Join(c.DataDir, "clips"))
	c.YtDlpBinary = envOrDefault("YTDLP_BINARY", "yt-dlp")
	c.ReadwiseToken = strings.TrimSpace(os.Getenv("READWISE_TOKEN"))
	c.NotifyWebhookURL = strings.TrimSpace(os.Getenv("NOTIFY_WEBHOOK_URL"))
	c.TelegramBotToken = strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
	c.TelegramChatID = strings.TrimSpace(os.Getenv("TELEGRAM_CHAT_ID"))
	c.ObsidianExportDir = strings.TrimSpace(os.Getenv("OBSIDIAN_EXPORT_DIR"))
	c.NotionToken = strings.TrimSpace(os.Getenv("NOTION_TOKEN"))
	c.NotionDatabaseID = strings.TrimSpace(os.Getenv("NOTION_DATABASE_ID"))
	c.TTSAPIKey = strings.TrimSpace(os.Getenv("TTS_API_KEY"))
	c.TTSModel = strings.TrimSpace(os.Getenv("TTS_MODEL"))
	c.TTSVoice = envOrDefault("TTS_VOICE", "Kore")
	c.TTSStyle = strings.TrimSpace(os.Getenv("TTS_STYLE"))
	c.TTSBaseURL = strings.TrimRight(envOrDefault("TTS_BASE_URL", "https://generativelanguage.googleapis.com"), "/")
	// 正整数才覆盖默认值；非法值不静默归零。
	c.TTSTimeoutSeconds = 120
	if v, err := strconv.Atoi(os.Getenv("TTS_TIMEOUT_SECONDS")); err == nil && v > 0 {
		c.TTSTimeoutSeconds = v
	}
	c.TTSMaxChars = 600
	if v, err := strconv.Atoi(os.Getenv("TTS_MAX_CHARS")); err == nil && v > 0 {
		c.TTSMaxChars = v
	}
	c.TTSCallsPerSource = 1
	if v, err := strconv.Atoi(os.Getenv("TTS_MAX_CALLS_PER_SOURCE")); err == nil && v > 0 {
		c.TTSCallsPerSource = v
	}

	if c.SessionSecret == "" {
		return nil, fmt.Errorf("SESSION_SECRET 必须设置")
	}
	if err := c.ValidatePod(); err != nil {
		return nil, err
	}
	if raw := os.Getenv("LEARNING_EMBEDDING_DIMENSIONS"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 2048 {
			return nil, fmt.Errorf("LEARNING_EMBEDDING_DIMENSIONS 必须为1至2048的整数")
		}
		c.EmbeddingDimensions = n
	}
	if err := c.ValidateRerank(); err != nil {
		return nil, err
	}
	if err := c.ValidateEmbedding(); err != nil {
		return nil, err
	}
	// 受信任代理：逗号分隔的 CIDR（如 127.0.0.1/32, 10.0.0.0/8）
	if raw := os.Getenv("TRUSTED_PROXIES"); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if _, _, err := net.ParseCIDR(part); err != nil {
				return nil, fmt.Errorf("TRUSTED_PROXIES 含非法 CIDR %q: %w", part, err)
			}
			c.TrustedProxies = append(c.TrustedProxies, part)
		}
	}
	if c.VoiceASRProvider != "" && c.VoiceASRProvider != "groq" && c.VoiceASRProvider != "openai" {
		return nil, fmt.Errorf("VOICE_ASR_PROVIDER 必须是 groq 或 openai")
	}
	if (c.VoiceASRBaseURL == "") != (c.VoiceASRAPIKey == "") {
		return nil, fmt.Errorf("VOICE_ASR_BASE_URL 与 VOICE_ASR_API_KEY 必须成组配置")
	}
	if c.VoiceASRBaseURL != "" {
		u, e := url.Parse(c.VoiceASRBaseURL)
		if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("VOICE_ASR_BASE_URL 须为不含认证信息、查询参数或片段的HTTP(S)地址")
		}
	}
	if c.VoiceASRBaseURL != "" && (c.VoiceASRProvider == "" || c.VoiceASRModel == "") {
		return nil, fmt.Errorf("自定义语音连接须明确设置 provider 和 model")
	}
	if err := c.ValidateNoteExport(); err != nil {
		return nil, err
	}
	return c, nil
}

// ValidateNoteExport 校验外部笔记同步配置：
// Obsidian 目录必须是绝对路径（否则会写入进程工作目录）；Notion 令牌与数据库 ID 必须成组配置。
func (c *Config) ValidateNoteExport() error {
	if c.ObsidianExportDir != "" && !filepath.IsAbs(c.ObsidianExportDir) {
		return fmt.Errorf("OBSIDIAN_EXPORT_DIR 必须是绝对路径")
	}
	if (strings.TrimSpace(c.NotionToken) == "") != (strings.TrimSpace(c.NotionDatabaseID) == "") {
		return fmt.Errorf("NOTION_TOKEN 与 NOTION_DATABASE_ID 必须成组配置")
	}
	return nil
}

// PublicSchemeIsHTTPS 返回 PUBLIC_URL 是否使用 https（用于 Secure Cookie 判定）。
func (c *Config) PublicSchemeIsHTTPS() bool {
	return strings.HasPrefix(c.PublicURL, "https://")
}

// EnsureDirs 创建 DataDir/EvidenceDir/TempDir/BackupDir。
func (c *Config) EnsureDirs() error {
	for _, d := range []string{c.DataDir, c.EvidenceDir, c.TempDir, c.BackupDir, c.NarrationDir, c.VoiceDir, c.ClipDir} {
		if d == "" {
			continue
		}
		mode := os.FileMode(0o755)
		if d == c.VoiceDir {
			mode = 0o700
		}
		if err := os.MkdirAll(d, mode); err != nil {
			return fmt.Errorf("创建目录 %s: %w", d, err)
		}
	}
	return nil
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// KnowledgeReviewModel chooses the optional review model on the existing POD connection.
func (c *Config) KnowledgeReviewModel() string {
	if c.PodReviewModel != "" {
		return c.PodReviewModel
	}
	return c.PodModel
}

// KnowledgeStageModels resolves optional stage overrides on the POD connection.
// Callers freeze the returned values when admitting a new workflow.
func (c *Config) KnowledgeStageModels() map[string]string {
	fallback := func(v string) string {
		if v != "" {
			return v
		}
		return c.PodModel
	}
	return map[string]string{
		"discover": fallback(c.PodDiscoveryModel), "select": fallback(c.PodSelectionModel),
		"write": fallback(c.PodWriteModel), "revise": fallback(c.PodWriteModel),
		"review": c.KnowledgeReviewModel(), "review_final": c.KnowledgeReviewModel(),
		"weekly_review": fallback(c.PodLearningReviewModel),
	}
}

// ValidateEmbedding never inherits credentials or a route from text/audio providers.
func (c *Config) ValidateEmbedding() error {
	count := 0
	for _, v := range []string{c.EmbeddingBaseURL, c.EmbeddingAPIKey, c.EmbeddingModel} {
		if v != "" {
			count++
		}
	}
	if count == 0 && c.EmbeddingDimensions == 0 && c.EmbeddingProfile == "" {
		return nil
	}
	if count != 3 {
		return fmt.Errorf("LEARNING_EMBEDDING_BASE_URL / API_KEY / MODEL 必须成组配置")
	}
	u, err := url.Parse(c.EmbeddingBaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("LEARNING_EMBEDDING_BASE_URL 必须为无认证信息、查询或片段的HTTP(S)地址")
	}
	if strings.ContainsAny(c.EmbeddingAPIKey+c.EmbeddingModel, "\r\n") || len(c.EmbeddingModel) > 200 || c.EmbeddingDimensions < 0 || c.EmbeddingDimensions > 2048 {
		return fmt.Errorf("LEARNING_EMBEDDING 配置无效")
	}
	if c.EmbeddingProfile != "" && (c.EmbeddingProfile != "jina-retrieval-v1" || u.Scheme != "https" || u.Hostname() != "api.jina.ai" || !strings.HasPrefix(c.EmbeddingModel, "jina-embeddings-v5-text-")) {
		return fmt.Errorf("LEARNING_EMBEDDING_PROFILE 与连接/模型不兼容")
	}
	return nil
}

// QuestionStudyModels resolves the new task's explicit fallback chain only.
func (c *Config) QuestionStudyModels() (generation, review string) {
	generation = c.PodQuestionStudyModel
	if generation == "" {
		generation = c.PodModel
	}
	review = c.PodQuestionStudyReviewModel
	if review == "" {
		review = c.PodReviewModel
	}
	if review == "" {
		review = c.PodModel
	}
	return
}

// ValidateRerank rejects incomplete independent routes without exposing secrets.
func (c *Config) ValidateRerank() error {
	if c.RerankBaseURL == "" && c.RerankAPIKey == "" && c.RerankModel == "" {
		return nil
	}
	u, e := url.Parse(c.RerankBaseURL)
	if c.RerankAPIKey == "" || c.RerankModel == "" || len(c.RerankModel) > 200 || e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(c.RerankAPIKey+c.RerankModel, "\r\n") {
		return fmt.Errorf("LEARNING_RERANK_BASE_URL/API_KEY/MODEL 必须是完整有效配置")
	}
	return nil
}
