package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testWAV 构造一个合法的最小 WAV（44 字节头 + 少量静音数据）。
func testWAV(payloadLen int) []byte {
	buf := make([]byte, 44+payloadLen)
	copy(buf[0:4], "RIFF")
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	copy(buf[36:40], "data")
	return buf
}

// TestGeminiTTS_AvailableOnlyFromConfig 验证可用性只看本地配置，不发网络请求。
func TestGeminiTTS_AvailableOnlyFromConfig(t *testing.T) {
	if NewGeminiTTSProvider("", "gemini-x", "Kore", "").Available() {
		t.Error("缺 key 时应不可用")
	}
	if NewGeminiTTSProvider("k", "", "Kore", "").Available() {
		t.Error("缺模型时应不可用")
	}
	if !NewGeminiTTSProvider("k", "gemini-x", "Kore", "").Available() {
		t.Error("配置齐全时应可用")
	}
}

// TestGeminiTTS_PreflightErrors 验证预检给出可操作提示且不发请求。
func TestGeminiTTS_PreflightErrors(t *testing.T) {
	if _, err := NewGeminiTTSProvider("", "m", "Kore", "").Preflight(); err == nil || !strings.Contains(err.Error(), "TTS_API_KEY") {
		t.Errorf("缺 key 的预检错误应点名 TTS_API_KEY: %v", err)
	}
	if _, err := NewGeminiTTSProvider("k", "", "Kore", "").Preflight(); err == nil || !strings.Contains(err.Error(), "TTS_MODEL") {
		t.Errorf("缺模型的预检错误应点名 TTS_MODEL: %v", err)
	}
	msg, err := NewGeminiTTSProvider("k", "gemini-x", "Kore", "calm").Preflight()
	if err != nil || !strings.Contains(msg, "gemini-x") || !strings.Contains(msg, "calm") {
		t.Fatalf("预检结论异常: %q %v", msg, err)
	}
}

// TestGeminiTTS_SynthesizeSingleRequest 验证一次 Synthesize 只发一次请求，
// 请求体含模型/音色/音频格式与开场白，并把返回音频落盘。
func TestGeminiTTS_SynthesizeSingleRequest(t *testing.T) {
	var hits int32
	var gotKey, gotModel, gotVoice, gotText string
	var gotFormat map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.URL.Path != "/v1beta/interactions" {
			t.Errorf("路径应为 /v1beta/interactions，实际 %s", r.URL.Path)
		}
		gotKey = r.Header.Get("x-goog-api-key")
		var body struct {
			Model          string         `json:"model"`
			ResponseFormat map[string]any `json:"response_format"`
			GenerationCfg  map[string]any `json:"generation_config"`
			Input          []struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("请求体不是合法 JSON: %v", err)
		}
		gotModel = body.Model
		gotFormat = body.ResponseFormat
		if len(body.Input) > 0 && len(body.Input[0].Content) > 0 {
			gotText = body.Input[0].Content[0].Text
		}
		if cfg, ok := body.GenerationCfg["speech_config"].([]any); ok && len(cfg) > 0 {
			if m, ok := cfg[0].(map[string]any); ok {
				gotVoice, _ = m["voice"].(string)
			}
		}
		wav := testWAV(64)
		resp := map[string]any{
			"steps": []any{map[string]any{
				"type": "model_output",
				"content": []any{map[string]any{
					"type": "audio",
					"data": base64.StdEncoding.EncodeToString(wav),
				}},
			}},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	p := NewGeminiTTSProvider("secret-key", "gemini-tts-x", "Kore", "calm").WithBaseURL(srv.URL)
	out := filepath.Join(t.TempDir(), "n.wav")
	res, err := p.SynthesizeContext(context.Background(), "这是一段解说", "", out)
	if err != nil {
		t.Fatalf("合成失败: %v", err)
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("必须只发一次请求，实际 %d", hits)
	}
	if gotKey != "secret-key" || gotModel != "gemini-tts-x" || gotVoice != "Kore" {
		t.Errorf("请求字段异常 key=%q model=%q voice=%q", gotKey, gotModel, gotVoice)
	}
	if gotFormat["type"] != "audio" || gotFormat["mime_type"] != "audio/wav" {
		t.Errorf("response_format 异常: %v", gotFormat)
	}
	if !strings.HasPrefix(gotText, "AI 解说") || !strings.Contains(gotText, "这是一段解说") {
		t.Errorf("请求文本应带固定开场白: %q", gotText)
	}
	if res.CharCount != len([]rune(gotText)) || res.Voice != "Kore" || res.Model != "gemini-tts-x" {
		t.Errorf("结果字段异常: %+v", res)
	}
	info, statErr := os.Stat(out)
	if statErr != nil || info.Size() == 0 {
		t.Fatalf("产物未落盘: %v", statErr)
	}
}

// TestGeminiTTS_NoRetryOnQuota 验证 429 只发一次、错误原样返回，不做自动重试。
func TestGeminiTTS_NoRetryOnQuota(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"quota exceeded"}}`))
	}))
	defer srv.Close()
	p := NewGeminiTTSProvider("k", "m", "Kore", "").WithBaseURL(srv.URL)
	_, err := p.SynthesizeContext(context.Background(), "文本", "", filepath.Join(t.TempDir(), "x.wav"))
	if err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("应返回 429 错误: %v", err)
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("不得重试，实际请求 %d 次", hits)
	}
}

// TestGeminiTTS_MissingAudioBlock 验证响应没有音频块时明确报错。
func TestGeminiTTS_MissingAudioBlock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"steps":[]}`))
	}))
	defer srv.Close()
	p := NewGeminiTTSProvider("k", "m", "Kore", "").WithBaseURL(srv.URL)
	_, err := p.SynthesizeContext(context.Background(), "文本", "", filepath.Join(t.TempDir(), "x.wav"))
	if err == nil || !strings.Contains(err.Error(), "音频块") {
		t.Fatalf("应报缺音频块: %v", err)
	}
}

// TestGeminiTTS_EmptyTextRejected 验证空文本不发起请求。
func TestGeminiTTS_EmptyTextRejected(t *testing.T) {
	p := NewGeminiTTSProvider("k", "m", "Kore", "")
	if _, err := p.SynthesizeContext(context.Background(), "   ", "", filepath.Join(t.TempDir(), "x.wav")); err == nil {
		t.Fatal("空文本应报错")
	}
}

// TestGeminiTTS_GetNameAndVoice 验证审计字段。
func TestGeminiTTS_GetNameAndVoice(t *testing.T) {
	p := NewGeminiTTSProvider("k", "m", "", "")
	if p.Name() != "gemini-tts" || p.DefaultVoice() != "Kore" {
		t.Errorf("Name/DefaultVoice 异常: %q %q", p.Name(), p.DefaultVoice())
	}
}

// TestTruncateToBudget 验证单次请求预算的确定性截断规则。
func TestTruncateToBudget(t *testing.T) {
	if got, cut := TruncateToBudget("短文本", 100); got != "短文本" || cut {
		t.Errorf("未超预算不应裁剪: %q %v", got, cut)
	}
	long := "第一句话。第二句话。第三句话。"
	got, cut := TruncateToBudget(long, 8)
	if !cut || got != "第一句话。" {
		t.Errorf("应在句末断开: %q %v", got, cut)
	}
	noEnd := strings.Repeat("字", 20)
	got, cut = TruncateToBudget(noEnd, 7)
	if !cut || len([]rune(got)) != 7 {
		t.Errorf("无句末时应按字符截断且不裂开字符: %q %v", got, cut)
	}
	if got, _ := TruncateToBudget(noEnd, 0); got != noEnd {
		t.Errorf("预算为 0 表示不限制: %q", got)
	}
}

// TestGeminiTTS_WithSynthFuncAndOptions 验证测试注入与可选配置分支。
func TestGeminiTTS_WithSynthFuncAndOptions(t *testing.T) {
	injected := func(ctx context.Context, text, voice, outPath string) error {
		return os.WriteFile(outPath, testWAV(8), 0o600)
	}
	p := NewGeminiTTSProvider("", "", "Kore", "").WithSynthTimeout(5 * time.Second).WithSynthFunc(injected)
	if !p.Available() {
		t.Fatal("注入合成函数后应可用")
	}
	msg, err := p.Preflight()
	if err != nil || !strings.Contains(msg, "注入") {
		t.Fatalf("注入模式的预检结论异常: %q %v", msg, err)
	}
	out := filepath.Join(t.TempDir(), "x.wav")
	res, err := p.Synthesize("文本", "", out)
	if err != nil || res.Voice != "Kore" {
		t.Fatalf("注入合成失败: %+v %v", res, err)
	}
	// 非正超时保持原值（不归零）。
	p2 := NewGeminiTTSProvider("k", "m", "Kore", "").WithSynthTimeout(0)
	if p2.timeout <= 0 {
		t.Fatalf("超时应保持正值: %v", p2.timeout)
	}
	// 空 baseURL 不覆盖默认端点。
	p3 := NewGeminiTTSProvider("k", "m", "Kore", "").WithBaseURL("  ")
	if !strings.HasPrefix(p3.baseURL, "https://generativelanguage.googleapis.com") {
		t.Fatalf("空 baseURL 不应覆盖默认: %q", p3.baseURL)
	}
}

// TestGeminiTTS_SynthFuncMissingFile 验证注入函数不落盘时报错。
func TestGeminiTTS_SynthFuncMissingFile(t *testing.T) {
	p := NewGeminiTTSProvider("", "", "Kore", "").WithSynthFunc(func(ctx context.Context, text, voice, outPath string) error { return nil })
	if _, err := p.Synthesize("文本", "", filepath.Join(t.TempDir(), "none.wav")); err == nil {
		t.Fatal("产物不存在应报错")
	}
}

// TestGeminiTTS_UnavailableSynthesize 验证缺凭证时合成直接报错且不发请求。
func TestGeminiTTS_UnavailableSynthesize(t *testing.T) {
	p := NewGeminiTTSProvider("", "m", "Kore", "")
	if _, err := p.SynthesizeContext(context.Background(), "文本", "", filepath.Join(t.TempDir(), "x.wav")); err == nil || !strings.Contains(err.Error(), "不可用") {
		t.Fatalf("缺凭证应报不可用: %v", err)
	}
}

// TestGeminiTTS_CustomHTTPClientAndBadPayloads 覆盖自定义客户端与异常响应分支。
func TestGeminiTTS_CustomHTTPClientAndBadPayloads(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"non-json", "not json at all", "不是合法 JSON"},
		{"bad-base64", `{"steps":[{"type":"model_output","content":[{"type":"audio","data":"!!!"}]}]}`, "base64"},
		{"not-wav", `{"steps":[{"type":"model_output","content":[{"type":"audio","data":"aGVsbG8="}]}]}`, "WAV"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			p := NewGeminiTTSProvider("k", "m", "Kore", "").WithBaseURL(srv.URL)
			p.httpClient = srv.Client()
			_, err := p.SynthesizeContext(context.Background(), "文本", "", filepath.Join(t.TempDir(), "x.wav"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("应报 %q: %v", tc.want, err)
			}
		})
	}
}

// TestGeminiTTS_OutputAudioFallback 验证 output_audio 顶层字段的兼容读取。
func TestGeminiTTS_OutputAudioFallback(t *testing.T) {
	wav := testWAV(16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"output_audio": map[string]any{"data": base64.StdEncoding.EncodeToString(wav)},
		})
	}))
	defer srv.Close()
	p := NewGeminiTTSProvider("k", "m", "Kore", "").WithBaseURL(srv.URL)
	out := filepath.Join(t.TempDir(), "x.wav")
	if _, err := p.SynthesizeContext(context.Background(), "文本", "", out); err != nil {
		t.Fatalf("output_audio 回退应成功: %v", err)
	}
	if info, err := os.Stat(out); err != nil || info.Size() == 0 {
		t.Fatalf("产物异常: %v", err)
	}
}

// TestGeminiTTS_TimeoutAndShortAudio 覆盖超时分支与短音频边界。
func TestGeminiTTS_TimeoutAndShortAudio(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{"steps":[]}`))
	}))
	defer slow.Close()
	p := NewGeminiTTSProvider("k", "m", "Kore", "").WithBaseURL(slow.URL).WithSynthTimeout(time.Millisecond)
	_, err := p.SynthesizeContext(context.Background(), "文本", "", filepath.Join(t.TempDir(), "x.wav"))
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("应报超时: %v", err)
	}

	short := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"steps": []any{map[string]any{"type": "model_output", "content": []any{map[string]any{"type": "audio", "data": base64.StdEncoding.EncodeToString([]byte("RI"))}}}},
		})
	}))
	defer short.Close()
	p2 := NewGeminiTTSProvider("k", "m", "Kore", "").WithBaseURL(short.URL)
	if _, err := p2.SynthesizeContext(context.Background(), "文本", "", filepath.Join(t.TempDir(), "x.wav")); err == nil {
		t.Fatal("过短音频应报错")
	}
}

// TestGeminiTTS_LongNonJSONResponseIsTruncated 验证错误信息被截断（不回显整段响应）。
func TestGeminiTTS_LongNonJSONResponseIsTruncated(t *testing.T) {
	long := strings.Repeat("x", 500)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(long))
	}))
	defer srv.Close()
	p := NewGeminiTTSProvider("k", "m", "Kore", "").WithBaseURL(srv.URL)
	_, err := p.SynthesizeContext(context.Background(), "文本", "", filepath.Join(t.TempDir(), "x.wav"))
	if err == nil || !strings.Contains(err.Error(), "…") || strings.Contains(err.Error(), long) {
		t.Fatalf("错误信息应被截断: %v", err)
	}
}

// TestGeminiTTS_RequestFailureAndWriteFailure 覆盖连接失败与写盘失败分支。
func TestGeminiTTS_RequestFailureAndWriteFailure(t *testing.T) {
	p := NewGeminiTTSProvider("k", "m", "Kore", "").WithBaseURL("http://127.0.0.1:1").WithSynthTimeout(2 * time.Second)
	if _, err := p.SynthesizeContext(context.Background(), "文本", "", filepath.Join(t.TempDir(), "x.wav")); err == nil || !strings.Contains(err.Error(), "请求失败") {
		t.Fatalf("应报请求失败: %v", err)
	}

	wav := testWAV(16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"steps": []any{map[string]any{"type": "model_output", "content": []any{map[string]any{"type": "audio", "data": base64.StdEncoding.EncodeToString(wav)}}}},
		})
	}))
	defer srv.Close()
	p2 := NewGeminiTTSProvider("k", "m", "Kore", "").WithBaseURL(srv.URL)
	bad := filepath.Join(t.TempDir(), "missing-dir", "x.wav")
	if _, err := p2.SynthesizeContext(context.Background(), "文本", "", bad); err == nil || !strings.Contains(err.Error(), "写入") {
		t.Fatalf("应报写盘失败: %v", err)
	}
}
