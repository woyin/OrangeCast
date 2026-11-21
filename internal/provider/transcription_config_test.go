package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTranscriptionTaskModelAndFormatReachWire(t *testing.T) {
	for _, tc := range []struct{ provider, model, format string }{{"openai", "gpt-4o-mini-transcribe", "json"}, {"openai", "whisper-1", "verbose_json"}, {"groq", "whisper-large-v3-turbo", "verbose_json"}} {
		t.Run(tc.provider+tc.model, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Error(err)
				}
				if r.FormValue("model") != tc.model || r.FormValue("response_format") != tc.format {
					t.Errorf("route=%s format=%s", r.FormValue("model"), r.FormValue("response_format"))
				}
				if tc.format == "json" && r.FormValue("timestamp_granularities[]") != "" {
					t.Error("unsupported timestamps sent")
				}
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"text":"测试","usage":{"input_tokens":12,"output_tokens":3}}`))
			}))
			defer srv.Close()
			sel := NewSelector("fixture", "fixture")
			sel.ApplySettings("", srv.URL, "", srv.URL)
			b, err := sel.BundleForTask(TaskConfig{Provider: tc.provider, Model: tc.model, Transcription: true})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "clip.wav")
			os.WriteFile(path, []byte("test"), 0600)
			res, err := b.Transcription.Transcribe(path)
			if err != nil || res.Text != "测试" || res.Model != "" || res.Usage.InputUnits != 12 {
				t.Fatalf("%+v %v", res, err)
			}
			if p, ok := b.Analysis.(*OpenAIProvider); ok && p.analysisModel != "" {
				t.Error("ASR model contaminated chat route")
			}
			if p, ok := b.Analysis.(*GroqProvider); ok && p.model != "" {
				t.Error("ASR model contaminated chat route")
			}
		})
	}
}

// TestSupportsTimestamps 验证节目入口的时间戳能力判定：默认模型支持时间戳，
// 纯文本模型被识别（个人语音仍可用），未知兼容模型按支持处理并由响应兜底。
func TestSupportsTimestamps(t *testing.T) {
	for _, tc := range []struct {
		provider, model string
		want            bool
	}{
		{"openai", "", true},
		{"openai", openaiTranscribeModel, true},
		{"openai", "whisper-1", true},
		{"openai", "gpt-4o-mini-transcribe", false},
		{"openai", "gpt-4o-transcribe", false},
		{"groq", "whisper-large-v3", true},
		{"groq", "whisper-large-v3-turbo", true},
		{"groq", "self-hosted-faster-whisper", true},
	} {
		if got := SupportsTimestamps(tc.provider, tc.model); got != tc.want {
			t.Errorf("SupportsTimestamps(%q,%q)=%v, want %v", tc.provider, tc.model, got, tc.want)
		}
	}
	// 默认节目转录模型必须支持时间戳，否则知识卡无法产生可核验引用。
	if !SupportsTimestamps("openai", "") || !SupportsTimestamps("groq", "") {
		t.Fatal("Provider 默认转录模型必须支持时间戳")
	}
	err := TimestampUnsupportedError("openai", "gpt-4o-mini-transcribe")
	if err == nil || !strings.Contains(err.Error(), "whisper-1") || !strings.Contains(err.Error(), "个人语音") {
		t.Fatalf("反馈应可操作并保留个人语音选项: %v", err)
	}
}

// TestOpenAITranscribeRequestsSegments 验证默认模型请求 verbose_json + segment 粒度，
// 并解析返回的 segment 时间戳与说话人标签。
func TestOpenAITranscribeRequestsSegments(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		if r.FormValue("response_format") != "verbose_json" || r.FormValue("timestamp_granularities[]") != "segment" {
			t.Errorf("默认模型必须请求分段时间戳: %v", r.MultipartForm.Value)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"model":"whisper-1","text":"测试","segments":[{"start":1.5,"end":3,"text":"第一段","speaker":"SPEAKER_00"},{"start":3,"end":4,"text":"第二段"}],"usage":{"input_tokens":4,"output_tokens":2}}`))
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "clip.wav")
	os.WriteFile(path, []byte("test"), 0600)
	o := NewOpenAIProvider("fixture").WithBaseURL(srv.URL)
	res, err := o.Transcribe(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Segments) != 2 || res.Segments[0].Start != 1.5 || res.Segments[0].Speaker != "SPEAKER_00" {
		t.Fatalf("分段与说话人标签应保留: %+v", res.Segments)
	}
	if res.MergedSegments != nil {
		t.Fatalf("无碎片时不应产生冗余派生分段: %+v", res.MergedSegments)
	}
}

func TestTranscriptionContextCanceledBeforeRequest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clip.wav")
	os.WriteFile(path, []byte("test"), 0600)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, p := range []interface {
		TranscribeContext(context.Context, string) (*TranscriptResult, error)
	}{NewOpenAIProvider("fixture").WithBaseURL("http://127.0.0.1:1"), NewGroqProvider("fixture").WithBaseURL("http://127.0.0.1:1")} {
		if _, err := p.TranscribeContext(ctx, path); err == nil {
			t.Error("canceled ASR should fail")
		}
	}
}
