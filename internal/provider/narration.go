// Package provider：解说音轨 TTS 合成（Gemini TTS，云端单次调用）。
//
// 设计要点：
//   - 每次调用都要计费并受供应商配额限制，因此 Provider 本身不做重试；
//     429/5xx/401 一律原样报错，由调用方显式决定是否重试。
//   - 接口抽象为 NarrationProvider，Provider 名与模型写入 narrations 表，便于审计。
//   - 每段解说仍以固定开场白"AI 解说："开头（听觉分级）。
//   - 单次请求有字符预算；超出时用 TruncateToBudget 做确定性截断，绝不拆成第二次请求。
package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// narrationOpeningLabel 是固定开场白（听觉分级，ADR-0019 第 2 节）。
const narrationOpeningLabel = "AI 解说："

// geminiTTSDefaultBaseURL 是 Google AI Studio / Gemini API 的默认端点。
const geminiTTSDefaultBaseURL = "https://generativelanguage.googleapis.com"

// GeminiTTSProvider 通过 Gemini TTS 的 interactions 接口合成解说音轨。
//
// 一次 Synthesize 只发一次 HTTP 请求：不解码重试、不自动分片。
// 需要更长文本时由调用方用 TruncateToBudget 先裁剪到预算内。
type GeminiTTSProvider struct {
	apiKey       string
	model        string
	defaultVoice string
	style        string
	baseURL      string
	timeout      time.Duration
	httpClient   *http.Client

	// synthFn 可注入的合成函数（测试用）；非空时跳过真实网络请求。
	synthFn func(ctx context.Context, text, voice, outPath string) error
}

// NewGeminiTTSProvider 构造 Gemini TTS Provider。
// apiKey 或 model 为空时 Available() 返回 false，调用方应跳过合成并给出可操作提示。
func NewGeminiTTSProvider(apiKey, model, defaultVoice, style string) *GeminiTTSProvider {
	if defaultVoice == "" {
		defaultVoice = "Kore"
	}
	return &GeminiTTSProvider{
		apiKey:       strings.TrimSpace(apiKey),
		model:        strings.TrimSpace(model),
		defaultVoice: defaultVoice,
		style:        strings.TrimSpace(style),
		baseURL:      geminiTTSDefaultBaseURL,
		timeout:      120 * time.Second,
	}
}

// WithBaseURL 覆盖端点（测试或代理场景）。
func (g *GeminiTTSProvider) WithBaseURL(baseURL string) *GeminiTTSProvider {
	if strings.TrimSpace(baseURL) != "" {
		g.baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	}
	return g
}

// WithSynthTimeout 设置单次合成超时。
func (g *GeminiTTSProvider) WithSynthTimeout(d time.Duration) *GeminiTTSProvider {
	if d > 0 {
		g.timeout = d
	}
	return g
}

// WithSynthFunc 注入测试用合成函数（生产代码不用）。
func (g *GeminiTTSProvider) WithSynthFunc(fn func(ctx context.Context, text, voice, outPath string) error) *GeminiTTSProvider {
	clone := *g
	clone.synthFn = fn
	return &clone
}

// Available 只检查本地配置，不发网络请求、不计费。
func (g *GeminiTTSProvider) Available() bool {
	if g.synthFn != nil {
		return true
	}
	return g.apiKey != "" && g.model != ""
}

// Name 返回 Provider 名（写入 narrations.provider 便于审计）。
func (g *GeminiTTSProvider) Name() string { return "gemini-tts" }

// DefaultVoice 返回默认音色标识。
func (g *GeminiTTSProvider) DefaultVoice() string { return g.defaultVoice }

// Preflight 预检：只报告本地配置是否可用，不调用付费服务、不落任何文件。
func (g *GeminiTTSProvider) Preflight() (string, error) {
	if g.synthFn != nil {
		return fmt.Sprintf("使用注入的合成函数（测试）；音色 %q", g.defaultVoice), nil
	}
	if strings.TrimSpace(g.apiKey) == "" {
		return "", fmt.Errorf("未配置 TTS_API_KEY：解说音轨不可用；原音与学习功能不受影响")
	}
	if strings.TrimSpace(g.model) == "" {
		return "", fmt.Errorf("未配置 TTS_MODEL：解说音轨不可用；请在 Google AI Studio 取得支持语音输出的模型名")
	}
	msg := fmt.Sprintf("Gemini TTS 已配置：模型 %q，音色 %q，端点 %s", g.model, g.defaultVoice, g.baseURL)
	if g.style != "" {
		msg += fmt.Sprintf("，风格 %q", g.style)
	}
	return msg + "；预检不发起请求，试听请加 --output", nil
}

// Synthesize 将 text 合成为 wav 写入 outPath（单次请求）。
func (g *GeminiTTSProvider) Synthesize(text, voice, outPath string) (*NarrationResult, error) {
	return g.SynthesizeContext(context.Background(), text, voice, outPath)
}

// SynthesizeContext 带上下文的单次合成。
// 不重试：任何非 2xx 都原样返回，避免在配额受限时重复消耗。
func (g *GeminiTTSProvider) SynthesizeContext(ctx context.Context, text, voice, outPath string) (*NarrationResult, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("合成文本为空")
	}
	if voice == "" {
		voice = g.defaultVoice
	}
	fullText := narrationOpeningLabel + "\n" + strings.TrimSpace(text)
	charCount := len([]rune(fullText))

	if g.synthFn != nil {
		if err := g.synthFn(ctx, fullText, voice, outPath); err != nil {
			return nil, err
		}
	} else {
		if !g.Available() {
			return nil, fmt.Errorf("Gemini TTS 不可用：缺少 TTS_API_KEY 或 TTS_MODEL")
		}
		if err := g.request(ctx, fullText, voice, outPath); err != nil {
			return nil, err
		}
	}
	info, err := os.Stat(outPath)
	if err != nil {
		return nil, fmt.Errorf("合成产物不存在（响应中无音频块）")
	}
	if info.Size() == 0 {
		return nil, fmt.Errorf("合成产物为空文件")
	}
	return &NarrationResult{AudioPath: outPath, CharCount: charCount, Voice: voice, Model: g.model}, nil
}

// request 发起唯一一次 HTTP 请求并把音频写到 outPath。
func (g *GeminiTTSProvider) request(ctx context.Context, text, voice, outPath string) error {
	content := map[string]any{"type": "text", "text": text}
	if g.style != "" {
		content["annotations"] = []map[string]any{{"type": "speech_metadata", "style": g.style}}
	}
	body := map[string]any{
		"model":           g.model,
		"input":           []map[string]any{{"type": "user_input", "content": []any{content}}},
		"response_format": map[string]any{"type": "audio", "mime_type": "audio/wav"},
		"generation_config": map[string]any{
			"speech_config": []map[string]any{{"voice": voice}},
		},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("构造请求失败: %w", err)
	}
	timeout := g.timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, g.baseURL+"/v1beta/interactions", bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("构造请求失败: %w", err)
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("x-goog-api-key", g.apiKey)

	client := g.httpClient
	if client == nil {
		client = &http.Client{}
	}
	resp, err := client.Do(req)
	if err != nil {
		if reqCtx.Err() != nil {
			return fmt.Errorf("Gemini TTS 请求超时（>%ds）或被取消；可能已计费，请核对后再显式重试", int(timeout.Seconds()))
		}
		return fmt.Errorf("Gemini TTS 请求失败: %w", err)
	}
	defer resp.Body.Close()
	payload, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if readErr != nil {
		return fmt.Errorf("读取 Gemini TTS 响应失败: %w", readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		reason := strings.TrimSpace(string(payload))
		if len(reason) > 400 {
			reason = reason[:400] + "…"
		}
		return fmt.Errorf("Gemini TTS 返回 %d：%s", resp.StatusCode, reason)
	}
	audio, err := extractInteractionAudio(payload)
	if err != nil {
		return err
	}
	if err := os.WriteFile(outPath, audio, 0o600); err != nil {
		return fmt.Errorf("写入合成产物失败: %w", err)
	}
	return nil
}

// extractInteractionAudio 从 interactions 响应中取出音频字节。
func extractInteractionAudio(payload []byte) ([]byte, error) {
	var doc struct {
		Steps []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Data string `json:"data"`
			} `json:"content"`
		} `json:"steps"`
		OutputAudio struct {
			Data string `json:"data"`
		} `json:"output_audio"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return nil, fmt.Errorf("Gemini TTS 响应不是合法 JSON：%s", truncateForError(string(payload), 300))
	}
	encoded := ""
	for _, step := range doc.Steps {
		if step.Type != "model_output" {
			continue
		}
		for _, block := range step.Content {
			if block.Type == "audio" && block.Data != "" {
				encoded = block.Data
			}
		}
	}
	if encoded == "" {
		encoded = doc.OutputAudio.Data
	}
	if encoded == "" {
		return nil, fmt.Errorf("Gemini TTS 响应中没有音频块：%s", truncateForError(string(payload), 300))
	}
	audio, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("音频块不是合法 base64: %w", err)
	}
	if len(audio) < 44 || string(audio[:4]) != "RIFF" {
		return nil, fmt.Errorf("音频块不是 WAV（前 4 字节 %q）", string(audio[:minInt(4, len(audio))]))
	}
	return audio, nil
}

// TruncateToBudget 把文本裁剪到 maxChars 个字符以内，优先在句末断开。
// 返回裁剪后的文本与是否发生裁剪。绝不把一个句子拆成两次请求——裁剪后仍是单次请求的输入。
func TruncateToBudget(text string, maxChars int) (string, bool) {
	trimmed := strings.TrimSpace(text)
	if maxChars <= 0 {
		return trimmed, false
	}
	runes := []rune(trimmed)
	if len(runes) <= maxChars {
		return trimmed, false
	}
	cut := runes[:maxChars]
	// 句末标点后断开，避免半句。找不到就退回到预算处。
	sentenceEnds := map[rune]bool{'。': true, '！': true, '？': true, '；': true, '.': true, '!': true, '?': true, ';': true}
	for i := len(cut) - 1; i >= 0; i-- {
		if sentenceEnds[cut[i]] {
			return strings.TrimSpace(string(cut[:i+1])), true
		}
	}
	return strings.TrimSpace(string(cut)), true
}

func truncateForError(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
