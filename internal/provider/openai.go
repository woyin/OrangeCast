package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// OpenAIProvider 兜底实现（第 9 题中间层：groq 主力、openai 可切换）。
// 转录走 /audio/transcriptions（gpt-4o-mini-transcribe），分析/QA/编辑角色走 /chat/completions。
// 说明：自定义 baseURL 的 OpenAI 兼容端点普遍未实现 /responses 与 response_format 参数，
// 故统一走 /chat/completions（官方 OpenAI 同样支持），结构约束以 schema 文本随提示词下发。
type OpenAIProvider struct {
	apiKey             string
	baseURL            string // 空则用默认
	analysisModel      string // 空则用默认
	transcriptionModel string
	providerName       string
}

const (
	openaiBaseURL = "https://api.openai.com/v1"
	// openaiTranscribeModel 是节目入口的默认转录模型：必须明确支持时间戳。
	// gpt-4o-mini-transcribe / gpt-4o-transcribe 只返回整段文本（json），
	// 不能产生 Segment，因而不能用于节目知识卡与引用（ADR-0008）。
	// whisper-1 返回 verbose_json + segment 时间戳；个人语音可用纯文本模型，见 SupportsTimestamps。
	openaiTranscribeModel = "whisper-1"
	openaiAnalysisModel   = "gpt-4.1-mini"
)

// SupportsTimestamps 判断配置的转录模型是否返回 Segment 时间戳。
// 空模型表示使用 Provider 默认（节目入口默认支持时间戳）。
// 已知纯文本模型：gpt-4o-transcribe / gpt-4o-mini-transcribe（官方只提供 json 整段文本）。
// 其他模型（whisper-1、兼容端点的自托管模型）按支持处理，由响应是否含 Segment 兜底校验。
func SupportsTimestamps(providerName, model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return true
	}
	switch providerName {
	case "openai", "pod":
		return !strings.Contains(m, "gpt-4o")
	default:
		return true
	}
}

// TimestampUnsupportedError 说明为什么不能用当前转录模型处理节目，并给出可操作建议。
func TimestampUnsupportedError(providerName, model string) error {
	return fmt.Errorf("转录模型 %s（%s）不返回时间戳，无法为节目生成可核验引用；请改用支持时间戳的模型（如 whisper-1 或 whisper-large-v3），个人语音笔记仍可使用纯文本模型",
		model, providerName)
}

// NewOpenAIProvider 构造 OpenAI Provider（兜底实现，与 Groq 对偶）。
// apiKey 必填；baseURL 默认为 api.openai.com，可用 WithBaseURL 覆盖（测试/兼容 API）。
func NewOpenAIProvider(apiKey string) *OpenAIProvider {
	return &OpenAIProvider{apiKey: apiKey}
}

// Name 返回 Provider 标识（"openai"）。
func (o *OpenAIProvider) Name() string {
	if o.providerName != "" {
		return o.providerName
	}
	return "openai"
}

// WithBaseURL 返回指向自定义 base URL 的新实例（测试/兼容 API 用）。
func (o *OpenAIProvider) WithBaseURL(url string) *OpenAIProvider {
	clone := *o
	clone.baseURL = url
	return &clone
}

// WithModel 返回使用指定分析模型的新实例。
func (o *OpenAIProvider) WithModel(model string) *OpenAIProvider {
	clone := *o
	clone.analysisModel = model
	return &clone
}

// WithTranscriptionModel freezes the audio route without changing chat models.
func (o *OpenAIProvider) WithTranscriptionModel(model string) *OpenAIProvider {
	clone := *o
	clone.transcriptionModel = model
	return &clone
}

// chatComplete 发送一次 POST /chat/completions，返回合成后的响应体。
// 集中 6 处重复的 baseURL 解析、鉴权、超时与 HTTP 错误处理；调用方各自 Unmarshal/解析。
// label 用于错误信息标注（哪个任务失败）。
func (o *OpenAIProvider) chatComplete(ctx context.Context, payload map[string]any, label string) ([]byte, error) {
	data, _, err := o.chatCompleteWithMeta(ctx, payload, label)
	return data, err
}

// chatCompleteWithMeta 以 /responses 风格载荷（model/instructions/input/text.format.schema）
// 调用 /chat/completions，并把 choices[0].message.content 合成为 {"output_text":...} 响应体，
// 使 Analyze/Scout 等调用方无需感知端点差异；usage 映射 prompt/completion tokens。
// 兼容端点不支持 response_format，schema 以文本追加到用户消息；非 JSON 响应体原样返回由调用方报错。
const jsonObjectOutputInstruction = "\n\n输出必须是 JSON 对象（不要输出任何其他文字）。"

func (o *OpenAIProvider) chatCompleteWithMeta(ctx context.Context, payload map[string]any, label string) ([]byte, int, error) {
	bURL := o.baseURL
	if bURL == "" {
		bURL = openaiBaseURL
	}
	system, _ := payload["instructions"].(string)
	user, _ := payload["input"].(string)
	if text, ok := payload["text"].(map[string]any); ok {
		if format, ok := text["format"].(map[string]any); ok {
			if schema, ok := format["schema"]; ok {
				if b, err := json.Marshal(schema); err == nil {
					user += "\n\n输出必须是 JSON，字段结构如下：\n" + string(b)
				}
			} else if format["type"] == "json_object" {
				// 兼容端点不支持 response_format：用提示词强制 JSON，否则
				// 推理型模型会输出 YAML/文本而非 JSON（08-17 Curator 实证）。
				user += jsonObjectOutputInstruction
			}
		}
	}
	chatPayload := map[string]any{
		"model": payload["model"],
		"messages": []map[string]any{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
	}
	if limit, ok := payload["max_completion_tokens"]; ok {
		chatPayload["max_completion_tokens"] = limit
	}
	buf, _ := json.Marshal(chatPayload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, bURL+"/chat/completions", bytes.NewReader(buf))
	if err != nil {
		return nil, 0, fmt.Errorf("openai %s 创建请求: %w", label, err)
	}
	req.Header.Set("Authorization", "Bearer "+o.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := doWithRetry(ctx, req)
	if err != nil {
		if marker := strings.LastIndex(err.Error(), "HTTP "); marker >= 0 {
			fields := strings.Fields(err.Error()[marker+5:])
			if len(fields) > 0 {
				if status, parseErr := strconv.Atoi(fields[0]); parseErr == nil {
					return nil, maxRetries, fmt.Errorf("openai %s 失败 HTTP %d: %w", label, status, err)
				}
			}
		}
		return nil, 0, fmt.Errorf("openai %s 请求: %w", label, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return nil, 0, fmt.Errorf("openai %s 失败 HTTP %d: %s", label, resp.StatusCode, string(data))
	}
	retries, _ := strconv.Atoi(resp.Header.Get("X-OrangeCast-Retry-Count"))
	var chat struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &chat); err != nil {
		return data, retries, nil
	}
	content := ""
	if len(chat.Choices) > 0 {
		content = chat.Choices[0].Message.Content
	}
	synth, _ := json.Marshal(map[string]any{
		"output_text": content,
		"model":       chat.Model,
		"usage":       map[string]any{"input_tokens": chat.Usage.PromptTokens, "output_tokens": chat.Usage.CompletionTokens},
	})
	return synth, retries, nil
}

// effectiveAnalysisModel 返回生效的分析模型：未显式配置时用官方默认。
// 自定义 baseURL 的兼容端点必须显式配置模型，否则官方默认模型名在端点上不存在。
func (o *OpenAIProvider) effectiveAnalysisModel() string {
	if o.analysisModel != "" {
		return o.analysisModel
	}
	return openaiAnalysisModel
}

// chatReportedModel 从 chatCompleteWithMeta 合成的响应体提取响应报告的实际模型（B03）。
func chatReportedModel(data []byte) string {
	var response struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(data, &response)
	return response.Model
}

// chatUsage 从 chatCompleteWithMeta 合成的响应体提取用量（input/output tokens 与重试次数）。
func chatUsage(data []byte, retryCounts ...int) TaskUsage {
	var response struct {
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	_ = json.Unmarshal(data, &response)
	retries := 0
	if len(retryCounts) > 0 {
		retries = retryCounts[0]
	}
	return TaskUsage{InputUnits: response.Usage.InputTokens, OutputUnits: response.Usage.OutputTokens, RetryCount: retries}
}

// Transcribe 用 OpenAI 语音识别，将音频转为带时间戳的转录片段。
func (o *OpenAIProvider) Transcribe(filePath string) (*TranscriptResult, error) {
	return o.TranscribeContext(context.Background(), filePath)
}

// TranscribeContext supports cancellation and model-specific response formats.
func (o *OpenAIProvider) TranscribeContext(ctx context.Context, filePath string) (*TranscriptResult, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	body := &bytes.Buffer{}
	w := multipart.NewWriter(body)
	model := o.transcriptionModel
	if model == "" {
		model = openaiTranscribeModel
	}
	_ = w.WriteField("model", model)
	format := "json"
	if SupportsTimestamps("openai", model) {
		format = "verbose_json"
		_ = w.WriteField("timestamp_granularities[]", "segment")
	}
	_ = w.WriteField("response_format", format)
	part, err := w.CreateFormFile("file", filepath.Base(filePath))
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(part, f); err != nil {
		return nil, err
	}
	w.Close()

	bURL := o.baseURL
	if bURL == "" {
		bURL = openaiBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, bURL+"/audio/transcriptions", body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+o.apiKey)
	req.Header.Set("Content-Type", w.FormDataContentType())
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("openai 转录请求: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("openai 转录失败 HTTP %d: %s", resp.StatusCode, string(data))
	}
	var raw struct {
		Model    string `json:"model"`
		Text     string `json:"text"`
		Language string `json:"language"`
		Usage    struct {
			InputTokens  int `json:"input_tokens"`
			PromptTokens int `json:"prompt_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
		Segments []struct {
			Start   float64 `json:"start"`
			End     float64 `json:"end"`
			Text    string  `json:"text"`
			Speaker string  `json:"speaker"`
		} `json:"segments"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("解析 openai 转录响应: %w", err)
	}
	res := &TranscriptResult{
		Language: raw.Language,
		Text:     raw.Text,
		Model:    raw.Model,
		Usage: TaskUsage{
			InputUnits:  firstNonZero(raw.Usage.InputTokens, raw.Usage.PromptTokens),
			OutputUnits: raw.Usage.OutputTokens,
		},
	}
	for i, s := range raw.Segments {
		res.Segments = append(res.Segments, Segment{
			ID:    fmt.Sprintf("seg-%04d", i+1),
			Start: s.Start, End: s.End, Text: strings.TrimSpace(s.Text), Speaker: strings.TrimSpace(s.Speaker),
		})
	}
	res.MergedSegments = MergedSegments(res.Segments)
	return res, nil
}

// Analyze 走 /chat/completions，schema 以文本随提示词下发（兼容官方与 OpenAI 兼容端点）。
// OpenAI 路径为单次整集调用，不存在分窗候选，因此不执行 K01 跨窗归并；
// 归并契约（ReduceKnowledgeCards/ValidateReducedCard）由 Groq 分窗路径与共享测试覆盖。
func (o *OpenAIProvider) Analyze(transcript string, segments []Segment) (*AnalyzeResult, error) {
	var sb strings.Builder
	for _, seg := range segments {
		sb.WriteString(fmt.Sprintf("[%s] %s\n", seg.ID, seg.Text))
	}
	aModel := o.effectiveAnalysisModel()
	payload := map[string]any{
		"model":        aModel,
		"instructions": analysisSystemPrompt,
		"input":        "请基于以下带编号片段的播客转录稿生成结构化知识卡片（citations 引用片段ID）：\n\n" + sb.String(),
		"text": map[string]any{
			"format": map[string]any{
				"type":   "json_schema",
				"name":   "knowledge_card",
				"strict": true,
				"schema": knowledgeCardSchema,
			},
		},
	}
	data, meta, err := o.chatCompleteWithMeta(context.Background(), payload, "分析")
	if err != nil {
		return nil, err
	}
	var r struct {
		OutputText string `json:"output_text"`
	}
	_ = json.Unmarshal(data, &r)
	card := &KnowledgeCard{}
	if err := parseJSONLoose(r.OutputText, card); err != nil {
		return nil, fmt.Errorf("解析 openai KnowledgeCard: %w", err)
	}
	return &AnalyzeResult{Card: card, Model: chatReportedModel(data), Usage: chatUsage(data, meta)}, nil
}

// Answer 检索相关 Segment 并基于证据回答查证型问题。
func (o *OpenAIProvider) Answer(question string, segments []Segment) (*QAResult, error) {
	chunks := Retrieve(BuildChunks(segments, 8), question, 5)
	if len(chunks) == 0 {
		return &QAResult{Answer: "暂无转录稿可用于回答。"}, nil
	}
	var ctxSB strings.Builder
	for i, c := range chunks {
		ctxSB.WriteString(fmt.Sprintf("[片段%d | %.0f-%.0fs] %s\n", i, c.Start, c.End, c.Text))
	}
	input := fmt.Sprintf("基于以下播客片段回答，输出 JSON {\"answer\":\"\",\"cited\":[编号]}。\n\n%s\n问题：%s", ctxSB.String(), question)
	payload := map[string]any{
		"model":        o.effectiveAnalysisModel(),
		"instructions": "你是播客内容助手。通过 cited 标注引用的片段编号。",
		"input":        input,
		"text": map[string]any{
			"format": map[string]any{
				"type":   "json_schema",
				"name":   "qa_result",
				"strict": true,
				"schema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"answer": map[string]any{"type": "string"},
						"cited":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
					},
					"required": []string{"answer", "cited"},
				},
			},
		},
	}
	data, err := o.chatComplete(context.Background(), payload, "QA")
	if err != nil {
		return nil, err
	}
	var r struct {
		OutputText string `json:"output_text"`
	}
	_ = json.Unmarshal(data, &r)
	var parsed struct {
		Answer string `json:"answer"`
		Cited  []int  `json:"cited"`
	}
	// 证据契约（ADR-0008）：只有模型明确引用、且引用可解析到真实片段时才返回答案。
	// 输出不是 JSON、或 cited 全部无效时清空答案，由上层按"证据不足"拒答。
	if err := parseJSONLoose(r.OutputText, &parsed); err != nil {
		return &QAResult{}, nil
	}
	sources := MapCitedToSources(chunks, parsed.Cited)
	if len(sources) == 0 {
		return &QAResult{}, nil
	}
	return &QAResult{Answer: parsed.Answer, Sources: sources}, nil
}

// GenerateHighlights 生成高光片段（ADR-0016）。
// 短节目单次提交；超长节目按窗口提取候选高光再归并，避免超出单请求上下文与费用上限。
// 每个窗口都必须调用：只有全部窗口都成功，结果才可能覆盖整集（含节目后半段）。
func (o *OpenAIProvider) GenerateHighlights(segments []Segment) (*HighlightSet, error) {
	if len(segments) == 0 {
		return nil, fmt.Errorf("无 Segment 可供生成高光")
	}
	windows := splitAnalysisWindows(segments, longTaskWindowCharBudget)
	out := &HighlightSet{}
	seenCite := map[string]bool{}
	for _, win := range windows {
		var sb strings.Builder
		for _, seg := range win {
			sb.WriteString(fmt.Sprintf("[%s] %s\n", seg.ID, seg.Text))
		}
		payload := map[string]any{
			"model":        o.effectiveAnalysisModel(),
			"instructions": highlightSystemPrompt,
			"input":        "请基于以下全部带编号片段的播客转录稿，选出最值得听的高光区间：\n\n" + sb.String(),
			"text": map[string]any{
				"format": map[string]any{
					"type":   "json_schema",
					"name":   "highlight_set",
					"strict": true,
					"schema": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"highlights": map[string]any{
								"type": "array",
								"items": map[string]any{
									"type": "object",
									"properties": map[string]any{
										"gist":      map[string]any{"type": "string"},
										"citations": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
									},
									"required": []string{"gist", "citations"},
								},
							},
						},
						"required": []string{"highlights"},
					},
				},
			},
		}
		data, meta, err := o.chatCompleteWithMeta(context.Background(), payload, "高光")
		if err != nil {
			return nil, err
		}
		var r struct {
			OutputText string `json:"output_text"`
		}
		_ = json.Unmarshal(data, &r)
		part := &HighlightSet{}
		if err := parseJSONLoose(r.OutputText, part); err != nil {
			return nil, fmt.Errorf("解析 openai 高光: %w", err)
		}
		if m := chatReportedModel(data); m != "" {
			out.Model = m
		}
		u := chatUsage(data, meta)
		out.Usage.InputUnits += u.InputUnits
		out.Usage.OutputUnits += u.OutputUnits
		out.Usage.RetryCount += u.RetryCount
		for _, h := range part.Highlights {
			key := strings.Join(h.Citations, ",")
			if key != "" && seenCite[key] {
				continue
			}
			if key != "" {
				seenCite[key] = true
			}
			out.Highlights = append(out.Highlights, h)
		}
	}
	if len(windows) > 1 {
		out.Highlights = spreadPick(out.Highlights, highlightMaxItems)
	}
	return out, nil
}

// Paraphrase 生成复述讲解（GeneratedDerivative，ADR-0018）。
// 与 Groq.Paraphrase 对偶：输出纯文本讲解，非逐字原文；参考片段由调用方传入。
func (o *OpenAIProvider) Paraphrase(question string, referenceSegments []Segment) (*ParaphraseResult, error) {
	if len(referenceSegments) == 0 {
		return nil, fmt.Errorf("复述讲解至少需要一个参考片段")
	}
	var sb strings.Builder
	for _, seg := range referenceSegments {
		sb.WriteString(fmt.Sprintf("[%s | %.0f-%.0fs] %s\n", seg.ID, seg.Start, seg.End, seg.Text))
	}
	refs := make([]string, 0, len(referenceSegments))
	for _, seg := range referenceSegments {
		refs = append(refs, seg.ID)
	}
	input := fmt.Sprintf("参考片段：\n%s\n\n用户的疑问：%s\n\n请基于参考片段重新讲解，帮用户理解。", sb.String(), question)
	payload := map[string]any{
		"model":        o.effectiveAnalysisModel(),
		"instructions": paraphraseSystemPrompt,
		"input":        input,
	}
	data, err := o.chatComplete(context.Background(), payload, "复述讲解")
	if err != nil {
		return nil, err
	}
	var r struct {
		OutputText string `json:"output_text"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("解析 openai 复述讲解响应: %w", err)
	}
	return &ParaphraseResult{Text: strings.TrimSpace(r.OutputText), ReferenceSegmentIDs: refs}, nil
}

// ReviewQuestions 生成可自我检验的问题与提示（K02 学习实践）。
// 与 Groq 对偶：问题挂 Citation，提示挂 Reference，身份不混淆。
// 超长节目按窗口生成候选问题再归并：每个窗口都必须调用，去重后取前 limit 条。
func (o *OpenAIProvider) ReviewQuestions(segments []Segment, limit int) (*PracticeSet, error) {
	if len(segments) == 0 {
		return nil, fmt.Errorf("生成练习问题至少需要一个片段")
	}
	if limit <= 0 || limit > 12 {
		limit = 6
	}
	windows := splitAnalysisWindows(segments, longTaskWindowCharBudget)
	set := &PracticeSet{}
	seenPrompt := map[string]bool{}
	perWin := limit
	if len(windows) > 1 {
		perWin = max(2, (limit+len(windows)-1)/len(windows))
	}
	for _, win := range windows {
		var sb strings.Builder
		for _, seg := range win {
			sb.WriteString(fmt.Sprintf("[%s] %s\n", seg.ID, seg.Text))
		}
		payload := map[string]any{
			"model":        o.effectiveAnalysisModel(),
			"instructions": practiceReviewSystemPrompt,
			"input":        fmt.Sprintf("请设计最多 %d 个自我检验问题：\n\n%s", perWin, sb.String()),
			"text":         map[string]any{"format": map[string]any{"type": "json_object"}},
		}
		data, err := o.chatComplete(context.Background(), payload, "练习问题")
		if err != nil {
			return nil, err
		}
		var r struct {
			OutputText string `json:"output_text"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return nil, fmt.Errorf("解析 openai 练习问题响应: %w", err)
		}
		part := &PracticeSet{}
		if err := parseJSONLoose(r.OutputText, part); err != nil {
			return nil, fmt.Errorf("解析练习问题 JSON: %w", err)
		}
		for _, item := range part.Items {
			q := strings.TrimSpace(item.Question)
			if q != "" && seenPrompt[q] {
				continue
			}
			if q != "" {
				seenPrompt[q] = true
			}
			set.Items = append(set.Items, item)
		}
	}
	// 上限在全部窗口调用之后统一裁剪，并均匀抽取：既覆盖节目后半段，
	// 也不因前几窗先凑满数量而丢掉后面的问题。
	set.Items = spreadPick(set.Items, limit)
	return set, nil
}

// StudyChatAnswer 学习对话一轮（GeneratedDerivative，ADR-0018 R3）。
// 与 Groq 对偶：把对话历史折叠进用户消息文本，保持窗口策略一致。
func (o *OpenAIProvider) StudyChatAnswer(question string, history []StudyChatMessage, candidates []Segment) (*StudyChatResult, error) {
	if len(candidates) == 0 {
		return &StudyChatResult{ScopeFeedback: "这已超出本集内容范围——我找不到任何相关片段来回答这个问题。"}, nil
	}
	retrieved := Retrieve(BuildChunks(candidates, 8), question, 6)
	if len(retrieved) == 0 {
		return &StudyChatResult{ScopeFeedback: "这已超出本集内容范围——我找不到任何相关片段来回答这个问题。"}, nil
	}
	var ctxSB strings.Builder
	for _, c := range retrieved {
		ctxSB.WriteString(fmt.Sprintf("[%s | %.0f-%.0fs] %s\n", c.SegmentID, c.Start, c.End, c.Text))
	}
	var histSB strings.Builder
	start := 0
	if len(history) > 6 {
		start = len(history) - 6
	}
	for _, m := range history[start:] {
		role := "用户"
		if m.Role == "assistant" {
			role = "助手"
		}
		histSB.WriteString(fmt.Sprintf("%s：%s\n", role, m.Content))
	}
	input := fmt.Sprintf("候选片段：\n%s\n对话历史：\n%s当前用户问题：%s", ctxSB.String(), histSB.String(), question)
	payload := map[string]any{
		"model":        o.effectiveAnalysisModel(),
		"instructions": studyChatSystemPrompt,
		"input":        input,
		"text": map[string]any{
			"format": map[string]any{
				"type":   "json_schema",
				"name":   "studychat_result",
				"strict": true,
				"schema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"answer":              map[string]any{"type": "string"},
						"referenceSegmentIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					},
					"required": []string{"answer", "referenceSegmentIds"},
				},
			},
		},
	}
	data, err := o.chatComplete(context.Background(), payload, "学习对话")
	if err != nil {
		return nil, err
	}
	var r struct {
		OutputText string `json:"output_text"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("解析 openai 学习对话响应: %w", err)
	}
	var parsed struct {
		Answer              string   `json:"answer"`
		ReferenceSegmentIDs []string `json:"referenceSegmentIds"`
	}
	if err := parseJSONLoose(r.OutputText, &parsed); err != nil {
		return nil, fmt.Errorf("解析 StudyChat 输出失败: %w", err)
	}
	if len(parsed.ReferenceSegmentIDs) == 0 || strings.TrimSpace(parsed.Answer) == "" {
		return &StudyChatResult{ScopeFeedback: "这已超出本集内容范围——我找不到任何相关片段来回答这个问题。"}, nil
	}
	validIDs := validReferenceIDs(parsed.ReferenceSegmentIDs, retrieved)
	if len(validIDs) == 0 {
		return &StudyChatResult{ScopeFeedback: "这已超出本集内容范围——我找不到任何相关片段来回答这个问题。"}, nil
	}
	return &StudyChatResult{
		Answer: &StudyChatMessage{
			Role:                "assistant",
			Content:             strings.TrimSpace(parsed.Answer),
			ReferenceSegmentIDs: validIDs,
		},
	}, nil
}

// CheckReference 主题锚定校验（ADR-0018 R3 硬约束二）。
func (o *OpenAIProvider) CheckReference(question, answer string, referenceSegments []Segment) (ReferenceCheckResult, error) {
	if len(referenceSegments) == 0 {
		return ReferenceCheckResult{Related: false, Reason: "无参考片段"}, nil
	}
	var sb strings.Builder
	for _, seg := range referenceSegments {
		sb.WriteString(fmt.Sprintf("[%s] %s\n", seg.ID, seg.Text))
	}
	input := fmt.Sprintf("用户问题：%s\n\nAI 回答：\n%s\n\n参考片段原文：\n%s", question, answer, sb.String())
	payload := map[string]any{
		"model":        o.effectiveAnalysisModel(),
		"instructions": referenceCheckSystemPrompt,
		"input":        input,
		"text": map[string]any{
			"format": map[string]any{
				"type":   "json_schema",
				"name":   "reference_check_result",
				"strict": true,
				"schema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"related": map[string]any{"type": "boolean"},
						"reason":  map[string]any{"type": "string"},
					},
					"required": []string{"related", "reason"},
				},
			},
		},
	}
	data, err := o.chatComplete(context.Background(), payload, "校验")
	if err != nil {
		return ReferenceCheckResult{}, err
	}
	var r struct {
		OutputText string `json:"output_text"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return ReferenceCheckResult{Related: false, Reason: "校验解析失败，保守拒绝"}, nil
	}
	var parsed struct {
		Related bool   `json:"related"`
		Reason  string `json:"reason"`
	}
	if err := parseJSONLoose(r.OutputText, &parsed); err != nil {
		return ReferenceCheckResult{Related: false, Reason: "校验解析失败，保守拒绝"}, nil
	}
	return ReferenceCheckResult{Related: parsed.Related, Reason: parsed.Reason}, nil
}
