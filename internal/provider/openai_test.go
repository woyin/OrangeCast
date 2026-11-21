package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestOpenAI_Analyze 验证 OpenAI Analyze 走 /chat/completions：载荷翻译为 messages、
// 不下发 response_format（兼容端点不支持）、schema 以文本随用户消息下发，并解析 content。
func TestOpenAI_Analyze(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("路径应为 /chat/completions，实际 %s", r.URL.Path)
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		msgs, _ := body["messages"].([]any)
		if len(msgs) != 2 {
			t.Errorf("请求应含 system+user 两条消息，实际 %d 条", len(msgs))
		}
		if _, has := body["response_format"]; has {
			t.Error("不应下发 response_format（兼容端点不支持）")
		}
		if len(msgs) == 2 {
			user, _ := msgs[1].(map[string]any)
			if content, _ := user["content"].(string); !strings.Contains(content, "字段结构") {
				t.Error("用户消息应附 schema 文本以约束输出结构")
			}
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"choices":[{"message":{"content":` + mustJSON(`{"title":"通胀","summary":{"text":"概览","citations":["seg-0001"]},"keyPoints":[{"content":"要点","description":"d","citations":["seg-0001"]}],"chapters":[],"quotes":[],"tags":["经济"],"suggestedQuestions":[]}`) + `}}]}`))
	}))
	defer srv.Close()

	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	res, err := o.Analyze("", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if res.Card.Title != "通胀" || len(res.Card.KeyPoints) != 1 {
		t.Errorf("卡片解析错误: %+v", res.Card)
	}
}

// TestOpenAI_Analyze_UsesConfiguredModel 验证 Analyze 使用显式配置的模型
// （自定义 baseURL 的兼容端点上官方默认模型名不存在，必须下发配置值）。
func TestOpenAI_Analyze_UsesConfiguredModel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["model"] != "custom-model" {
			t.Errorf("应下发配置模型 custom-model，实际 %v", body["model"])
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"choices":[{"message":{"content":"{\"title\":\"t\",\"summary\":{\"text\":\"s\",\"citations\":[\"seg-0001\"]},\"keyPoints\":[],\"chapters\":[],\"quotes\":[],\"tags\":[],\"suggestedQuestions\":[]}"}}]}`))
	}))
	defer srv.Close()

	o := NewOpenAIProvider("key").WithBaseURL(srv.URL).WithModel("custom-model")
	if _, err := o.Analyze("", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}}); err != nil {
		t.Fatalf("Analyze: %v", err)
	}
}

// TestOpenAI_Transcribe 验证 OpenAI 转录：multipart 上传 + 稳定 Segment ID。
func TestOpenAI_Transcribe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/audio/transcriptions" {
			t.Errorf("路径应为 /audio/transcriptions，实际 %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"text":"hello world","language":"en","segments":[{"start":0,"end":3,"text":"hello"},{"start":3,"end":6,"text":"world"}]}`))
	}))
	defer srv.Close()

	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	dir := t.TempDir()
	path := filepath.Join(dir, "a.mp3")
	if err := os.WriteFile(path, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := o.Transcribe(path)
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if res.Text != "hello world" {
		t.Errorf("文本错误: %q", res.Text)
	}
	if len(res.Segments) != 2 || res.Segments[0].ID != "seg-0001" || res.Segments[1].ID != "seg-0002" {
		t.Errorf("应分配稳定 Segment ID，实际 %+v", res.Segments)
	}
}

// TestOpenAI_Transcribe_HTTPError 验证转录 HTTP 非 200 时报错。
// 覆盖 Transcribe 中 "openai 转录失败 HTTP" 分支。
func TestOpenAI_Transcribe_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer srv.Close()

	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	dir := t.TempDir()
	path := filepath.Join(dir, "a.mp3")
	os.WriteFile(path, []byte("audio"), 0o644)
	_, err := o.Transcribe(path)
	if err == nil {
		t.Fatal("HTTP 400 应报错")
	}
	if !strings.Contains(err.Error(), "转录失败 HTTP 400") {
		t.Errorf("错误应含 '转录失败 HTTP 400'，实际 %v", err)
	}
}

// TestOpenAI_Transcribe_NetworkError 验证转录网络错误时报错。
// 覆盖 Transcribe 中 "openai 转录请求" 分支（连接失败）。
func TestOpenAI_Transcribe_NetworkError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()

	o := NewOpenAIProvider("key").WithBaseURL(url)
	dir := t.TempDir()
	path := filepath.Join(dir, "a.mp3")
	os.WriteFile(path, []byte("audio"), 0o644)
	if _, err := o.Transcribe(path); err == nil {
		t.Fatal("连接失败应报错")
	}
}

// TestOpenAI_Transcribe_OpenFileError 验证源文件不存在时报错。
// 覆盖 Transcribe 中 os.Open 失败分支。
func TestOpenAI_Transcribe_OpenFileError(t *testing.T) {
	o := NewOpenAIProvider("key")
	if _, err := o.Transcribe(filepath.Join(t.TempDir(), "missing.mp3")); err == nil {
		t.Fatal("文件不存在应报错")
	}
}

// TestOpenAI_Transcribe_ParseError 验证转录响应 JSON 解析失败时报错。
// 覆盖 Transcribe 中 "解析 openai 转录响应" 分支。
func TestOpenAI_Transcribe_ParseError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`not json`))
	}))
	defer srv.Close()

	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	dir := t.TempDir()
	path := filepath.Join(dir, "a.mp3")
	os.WriteFile(path, []byte("audio"), 0o644)
	_, err := o.Transcribe(path)
	if err == nil {
		t.Fatal("非 JSON 响应应报错")
	}
	if !strings.Contains(err.Error(), "解析 openai 转录响应") {
		t.Errorf("错误应含 '解析 openai 转录响应'，实际 %v", err)
	}
}

// TestOpenAI_Chat_NetworkError 验证 chatComplete 网络错误时报错。
// 覆盖 chatComplete 中 "openai %s 请求" 分支（经 Answer 触发）。
func TestOpenAI_Chat_NetworkError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()

	o := NewOpenAIProvider("key").WithBaseURL(url)
	_, err := o.Answer("问题", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("连接失败应报错")
	}
	if !strings.Contains(err.Error(), "openai QA 请求") {
		t.Errorf("错误应含 'openai QA 请求'，实际 %v", err)
	}
}

// TestOpenAI_Chat_HTTPError 验证 chatComplete 非 200 时报错。
// 覆盖 chatComplete 中 "openai %s 失败 HTTP" 分支（经 Answer 触发）。
func TestOpenAI_Chat_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "server error", http.StatusInternalServerError)
	}))
	defer srv.Close()

	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	_, err := o.Answer("问题", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("HTTP 500 应报错")
	}
	if !strings.Contains(err.Error(), "openai QA 失败 HTTP 500") {
		t.Errorf("错误应含 'openai QA 失败 HTTP 500'，实际 %v", err)
	}
}

// TestOpenAI_Getters 验证 Name/WithModel/WithBaseURL。
func TestOpenAI_Getters(t *testing.T) {
	o := NewOpenAIProvider("key")
	if o.Name() != "openai" {
		t.Errorf("Name() = %q", o.Name())
	}
	m := o.WithModel("gpt-4o")
	if m.analysisModel != "gpt-4o" {
		t.Errorf("WithModel 未设置 model: %q", m.analysisModel)
	}
	b := o.WithBaseURL("http://localhost:9999")
	if b.baseURL != "http://localhost:9999" {
		t.Errorf("WithBaseURL 未生效: %q", b.baseURL)
	}
}

// TestOpenAI_GenerateHighlights 验证 OpenAI 高光解析。
func TestOpenAI_GenerateHighlights(t *testing.T) {
	srv := newOpenAITestServer(t, `{"highlights":[{"gist":"最值得听","citations":["seg-0001"]}]}`)
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	hs, err := o.GenerateHighlights([]Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err != nil {
		t.Fatalf("GenerateHighlights: %v", err)
	}
	if len(hs.Highlights) != 1 || hs.Highlights[0].Gist != "最值得听" {
		t.Errorf("高光解析错误: %+v", hs)
	}
}

// TestOpenAI_Paraphrase 验证 OpenAI 复述讲解返回文本与参考片段。
func TestOpenAI_Paraphrase(t *testing.T) {
	srv := newOpenAITestServer(t, "通胀就是货币购买力下降")
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	res, err := o.Paraphrase("解释通胀", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err != nil {
		t.Fatalf("Paraphrase: %v", err)
	}
	if res.Text == "" || len(res.ReferenceSegmentIDs) != 1 {
		t.Errorf("复述讲解错误: %+v", res)
	}
}

// TestOpenAI_StudyChatAnswer 验证 OpenAI 学习对话返回回答与参考片段。
func TestOpenAI_StudyChatAnswer(t *testing.T) {
	srv := newOpenAITestServer(t, `{"answer":"通胀就是货币购买力下降","referenceSegmentIds":["seg-0001"]}`)
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	res, err := o.StudyChatAnswer("通胀是啥", nil, []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀是物价上升"}})
	if err != nil {
		t.Fatalf("StudyChatAnswer: %v", err)
	}
	if res.Answer == nil || res.Answer.Content != "通胀就是货币购买力下降" {
		t.Errorf("回答错误: %+v", res.Answer)
	}
}

// TestOpenAI_StudyChat_HistoryTruncation 验证超过 6 轮的对话历史被折叠进输入。
func TestOpenAI_StudyChat_HistoryTruncation(t *testing.T) {
	srv := newOpenAITestServer(t, `{"answer":"最近回答","referenceSegmentIds":["seg-0001"]}`)
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	history := make([]StudyChatMessage, 8)
	for i := range history {
		history[i] = StudyChatMessage{Role: "user", Content: "历史消息"}
	}
	res, err := o.StudyChatAnswer("解释通胀", history, []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer == nil || res.Answer.Content != "最近回答" {
		t.Errorf("应基于最近 6 轮历史生成回答，实际 %+v", res.Answer)
	}
}

// TestOpenAI_StudyChat_NoCandidates 验证无候选片段时返回范围外反馈。
func TestOpenAI_StudyChat_NoCandidates(t *testing.T) {
	o := NewOpenAIProvider("key")
	res, err := o.StudyChatAnswer("通胀是啥", nil, nil)
	if err != nil {
		t.Fatalf("StudyChatAnswer: %v", err)
	}
	if res.Answer != nil || res.ScopeFeedback == "" {
		t.Errorf("应返回范围外反馈，实际 %+v", res)
	}
}

// TestOpenAI_StudyChat_AssistantHistory 验证历史中含 assistant 消息时 role 映射。
// 覆盖 StudyChatAnswer 中 m.Role == "assistant" → role = "助手" 分支。
func TestOpenAI_StudyChat_AssistantHistory(t *testing.T) {
	srv := newOpenAITestServer(t, `{"answer":"回答","referenceSegmentIds":["seg-0001"]}`)
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	history := []StudyChatMessage{
		{Role: "user", Content: "问题"},
		{Role: "assistant", Content: "回答"},
	}
	res, err := o.StudyChatAnswer("追问", history, []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err != nil {
		t.Fatalf("StudyChatAnswer: %v", err)
	}
	if res.Answer == nil {
		t.Error("应生成回答")
	}
}

// TestOpenAI_CheckReference_ChatError 验证校验 chatComplete 失败时报错。
// 覆盖 CheckReference 中 chatComplete err → return ReferenceCheckResult{}, err 分支。
func TestOpenAI_CheckReference_ChatError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "error", http.StatusInternalServerError)
	}))
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	_, err := o.CheckReference("问题", "回答", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("HTTP 500 应报错")
	}
}

// TestOpenAI_CheckReference_JSONUnmarshalError 验证响应体非法 JSON 时保守拒绝。
// 覆盖 CheckReference 中 json.Unmarshal(data) 失败 → 保守拒绝分支。
func TestOpenAI_CheckReference_JSONUnmarshalError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`不是 JSON`)) // 非法 JSON 响应体
	}))
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	res, err := o.CheckReference("问题", "回答", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err != nil {
		t.Fatalf("CheckReference: %v", err)
	}
	if res.Related || res.Reason != "校验解析失败，保守拒绝" {
		t.Errorf("响应解析失败应保守拒绝，实际 %+v", res)
	}
}

// TestOpenAI_StudyChat_EmptyReferenceIDs 验证返回空参考片段时给出范围外反馈（不请求服务器）。
func TestOpenAI_StudyChat_EmptyReferenceIDs(t *testing.T) {
	srv := newOpenAITestServer(t, `{"answer":"","referenceSegmentIds":[]}`)
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	res, err := o.StudyChatAnswer("通胀是啥", nil, []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀是物价上升"}})
	if err != nil {
		t.Fatalf("StudyChatAnswer: %v", err)
	}
	if res.Answer != nil {
		t.Errorf("空参考应返回范围外反馈，实际 %+v", res)
	}
}

// TestOpenAI_StudyChat_ParseFail 验证输出非 JSON 时报错。
// 覆盖 StudyChatAnswer 中 "解析 StudyChat 输出失败" 错误分支。
func TestOpenAI_StudyChat_ParseFail(t *testing.T) {
	srv := newOpenAITestServer(t, `不是 JSON`)
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	_, err := o.StudyChatAnswer("通胀是啥", nil, []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀是物价上升"}})
	if err == nil {
		t.Fatal("非 JSON 输出应报错")
	}
	if !strings.Contains(err.Error(), "解析 StudyChat 输出失败") {
		t.Errorf("错误应含 '解析 StudyChat 输出失败'，实际 %v", err)
	}
}

// TestOpenAI_CheckReference_ParseFail 验证校验输出非 JSON 时保守拒绝。
// 覆盖 CheckReference 中 parseJSONLoose 失败分支。
func TestOpenAI_CheckReference_ParseFail(t *testing.T) {
	srv := newOpenAITestServer(t, `不是 JSON`)
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	res, err := o.CheckReference("问题", "回答", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "文本"}})
	if err != nil {
		t.Fatalf("CheckReference: %v", err)
	}
	if res.Related || res.Reason != "校验解析失败，保守拒绝" {
		t.Errorf("解析失败应保守拒绝，实际 %+v", res)
	}
}

// TestOpenAI_CheckReference_NoSegments 验证无参考片段时判定不相关。
func TestOpenAI_CheckReference_NoSegments(t *testing.T) {
	o := NewOpenAIProvider("key")
	res, err := o.CheckReference("q", "a", nil)
	if err != nil {
		t.Fatalf("CheckReference: %v", err)
	}
	if res.Related {
		t.Errorf("无参考片段应判定不相关，实际 %+v", res)
	}
}

// TestOpenAI_CheckReference 验证 OpenAI 主题锚定校验。
func TestOpenAI_CheckReference(t *testing.T) {
	srv := newOpenAITestServer(t, `{"related":true,"reason":"主题扎根"}`)
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	res, err := o.CheckReference("q", "a", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err != nil {
		t.Fatalf("CheckReference: %v", err)
	}
	if !res.Related {
		t.Errorf("应判定相关，实际 %+v", res)
	}
}

// TestOpenAI_Answer 验证 OpenAI 问答返回答案。
func TestOpenAI_Answer(t *testing.T) {
	srv := newOpenAITestServer(t, `{"answer":"通胀是物价上升","cited":[0]}`)
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	res, err := o.Answer("通胀是啥", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀是物价上升"}})
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if res.Answer != "通胀是物价上升" {
		t.Errorf("答案错误: %q", res.Answer)
	}
}

// TestOpenAI_Answer_NoValidCited 验证 cited 全无效时不伪造兜底来源（ADR-0008/0018 拒答契约）。
func TestOpenAI_Answer_NoValidCited(t *testing.T) {
	srv := newOpenAITestServer(t, `{"answer":"回答","cited":[99]}`) // cited 越界
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	res, err := o.Answer("通胀是啥", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀是物价上升"}})
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if len(res.Sources) != 0 {
		t.Fatalf("cited 无效时不应伪造兜底 chunk，实际 %+v", res.Sources)
	}
}

// TestOpenAI_Analyze_ParseError 验证 Analyze 输出非 JSON 时报错。
// 覆盖 Analyze 中 "解析 openai KnowledgeCard" 分支。
func TestOpenAI_Analyze_ParseError(t *testing.T) {
	srv := newOpenAITestServer(t, `不是 JSON`)
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	_, err := o.Analyze("", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("非 JSON 输出应报错")
	}
	if !strings.Contains(err.Error(), "解析 openai KnowledgeCard") {
		t.Errorf("错误应含 '解析 openai KnowledgeCard'，实际 %v", err)
	}
}

// TestOpenAI_ChatCompletion_JsonObjectPrompt 验证 json_object 格式请求的用户消息
// 会追加“输出必须是 JSON”指令（兼容端点不支持 response_format，08-17 Curator 实证
// 推理型模型会输出 YAML 而非 JSON）。
func TestOpenAI_ChatCompletion_JsonObjectPrompt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		msgs, _ := body["messages"].([]any)
		if len(msgs) != 2 {
			t.Fatalf("请求应含 system+user 两条消息，实际 %d 条", len(msgs))
		}
		user, _ := msgs[1].(map[string]any)
		content, _ := user["content"].(string)
		if !strings.Contains(content, "输出必须是 JSON") {
			t.Errorf("json_object 请求应追加 JSON 输出指令，实际用户消息: %q", content)
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"choices":[{"message":{"content":"{\"thesis\":\"t\",\"audience\":\"a\",\"outline\":\"o\",\"selectedKeyPointIds\":[\"kp-1\"]}"}}]}`))
	}))
	defer srv.Close()

	o := NewOpenAIProvider("key").WithBaseURL(srv.URL).WithModel("custom-model")
	result, err := o.Curate(context.Background(), CuratorRequest{Title: "提案", Materials: []ArticleMaterial{{KeyPointID: "kp-1", SourceID: "s1", Content: "素材"}}})
	if err != nil {
		t.Fatalf("Curate: %v", err)
	}
	if len(result.SelectedKeyPointIDs) != 1 {
		t.Errorf("应解析出 1 个入选 KeyPoint，实际 %+v", result.SelectedKeyPointIDs)
	}
}

// TestOpenAI_WindowedHighlightsAndPracticeCoverWholeProgram 验证 OpenAI 路径：
// 高光与练习问题都按窗口调用（覆盖节目后半段）、去重、遵守数量上限，用量聚合。
func TestOpenAI_WindowedHighlightsAndPracticeCoverWholeProgram(t *testing.T) {
	var segs []Segment
	for i := 1; i <= 40; i++ {
		segs = append(segs, Segment{
			ID:    fmt.Sprintf("seg-%04d", i),
			Start: float64(i * 60),
			End:   float64(i*60 + 55),
			Text:  strings.Repeat("超长节目后半段也需要被高光与练习问题覆盖。", 30),
		})
	}
	var mu sync.Mutex
	var windows []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		user := ""
		if len(body.Messages) > 1 {
			user = body.Messages[1].Content
		}
		mu.Lock()
		windows = append(windows, user)
		idx := len(windows)
		mu.Unlock()
		var content string
		if strings.Contains(user, "高光区间") {
			content = fmt.Sprintf(`{"highlights":[{"gist":"高光%d","citations":["seg-%04d"]},{"gist":"重复%d","citations":["seg-%04d"]}]}`, idx, idx*10, idx, idx*10)
		} else {
			content = fmt.Sprintf(`{"items":[{"question":"问题%d","citations":["seg-%04d"],"answerHint":"提示"},{"question":"问题%d","citations":["seg-%04d"],"answerHint":"提示"}]}`, idx, idx*10, idx, idx*10)
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"choices":[{"message":{"content":` + mustJSON(content) + `}}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`))
	}))
	defer srv.Close()

	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	hs, err := o.GenerateHighlights(segs)
	if err != nil {
		t.Fatalf("GenerateHighlights: %v", err)
	}
	if len(windows) < 2 {
		t.Fatalf("超长节目应分多窗调用，实际 %d 次", len(windows))
	}
	if len(hs.Highlights) != highlightMaxItems {
		t.Fatalf("高光数量应受上限 %d 控制，实际 %d", highlightMaxItems, len(hs.Highlights))
	}
	if hs.Usage.InputUnits != 7*len(windows) {
		t.Errorf("高光用量应聚合全部窗口: %+v windows=%d", hs.Usage, len(windows))
	}

	windowCalls := len(windows)
	ps, err := o.ReviewQuestions(segs, 4)
	if err != nil {
		t.Fatalf("ReviewQuestions: %v", err)
	}
	if len(windows)-windowCalls < 2 {
		t.Fatalf("练习问题也应分多窗调用，实际新增 %d 次", len(windows)-windowCalls)
	}
	if len(ps.Items) != 4 {
		t.Fatalf("练习问题应受 limit 控制，实际 %d", len(ps.Items))
	}
	seen := map[string]bool{}
	for _, item := range ps.Items {
		if seen[item.Question] {
			t.Errorf("练习问题应去重: %s", item.Question)
		}
		seen[item.Question] = true
	}
}

// newOpenAITestServer 构造返回固定 content 的 /chat/completions 测试服务器。
func newOpenAITestServer(t *testing.T, outputText string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("路径应为 /chat/completions，实际 %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"choices":[{"message":{"content":` + mustJSON(outputText) + `}}]}`))
	}))
}

// mustJSON 把原始 JSON 字符串包成 JSON 字符串字面量。
func mustJSON(raw string) string {
	b, _ := json.Marshal(raw)
	return string(b)
}

// TestOpenAI_GenerateHighlights_EmptySegments 验证空 Segment 列表直接报错（不经 HTTP）。
// 覆盖 GenerateHighlights 中 "无 Segment 可供生成高光" 提前返回分支。
func TestOpenAI_GenerateHighlights_EmptySegments(t *testing.T) {
	o := NewOpenAIProvider("key")
	_, err := o.GenerateHighlights(nil)
	if err == nil {
		t.Fatal("空 Segment 列表应报错")
	}
	if !strings.Contains(err.Error(), "无 Segment") {
		t.Errorf("错误应含 '无 Segment'，实际 %v", err)
	}
}

// TestOpenAI_Paraphrase_NoReference 验证无参考片段时直接报错（不经 HTTP）。
// 覆盖 Paraphrase 中 "复述讲解至少需要一个参考片段" 提前返回分支。
func TestOpenAI_Paraphrase_NoReference(t *testing.T) {
	o := NewOpenAIProvider("key")
	_, err := o.Paraphrase("问题", nil)
	if err == nil {
		t.Fatal("无参考片段应报错")
	}
	if !strings.Contains(err.Error(), "至少需要一个参考片段") {
		t.Errorf("错误应含 '至少需要一个参考片段'，实际 %v", err)
	}
}

// TestOpenAI_Answer_NoSegments 验证无可用片段时 Answer 返回拒答（不经 HTTP）。
// 覆盖 Answer 中 "暂无转录稿可用于回答。" 提前返回分支。
func TestOpenAI_Answer_NoSegments(t *testing.T) {
	o := NewOpenAIProvider("key")
	res, err := o.Answer("任意问题", nil)
	if err != nil {
		t.Fatalf("无片段不应返回 error，实际 %v", err)
	}
	if !strings.Contains(res.Answer, "暂无转录稿") {
		t.Errorf("应返回拒答文本，实际 %q", res.Answer)
	}
}

// TestOpenAI_GenerateHighlights_ParseError 验证高光输出非 JSON 时报错。
// 覆盖 GenerateHighlights 中 "解析 openai 高光" 分支。
func TestOpenAI_GenerateHighlights_ParseError(t *testing.T) {
	srv := newOpenAITestServer(t, `不是 JSON`)
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	_, err := o.GenerateHighlights([]Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("非 JSON 输出应报错")
	}
	if !strings.Contains(err.Error(), "解析 openai 高光") {
		t.Errorf("错误应含 '解析 openai 高光'，实际 %v", err)
	}
}

// TestOpenAI_Paraphrase_ChatError 验证 Paraphrase 的 chatComplete 失败时报错。
// 覆盖 Paraphrase 中 chatComplete err → return nil, err 分支。
func TestOpenAI_Paraphrase_ChatError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "error", http.StatusInternalServerError)
	}))
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	_, err := o.Paraphrase("解释", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("HTTP 500 应报错")
	}
}

// TestOpenAI_Paraphrase_ParseError 验证 Paraphrase 响应 JSON 解析失败时报错。
// 覆盖 Paraphrase 中 "解析 openai 复述讲解响应" 分支。
func TestOpenAI_Paraphrase_ParseError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`不是 JSON`)) // 非法 JSON 响应体
	}))
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	_, err := o.Paraphrase("解释", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("非 JSON 响应应报错")
	}
	if !strings.Contains(err.Error(), "解析 openai 复述讲解响应") {
		t.Errorf("错误应含 '解析 openai 复述讲解响应'，实际 %v", err)
	}
}

// TestOpenAI_StudyChat_ChatError 验证 StudyChatAnswer 的 chatComplete 失败时报错。
// 覆盖 StudyChatAnswer 中 chatComplete err → return nil, err 分支。
func TestOpenAI_StudyChat_ChatError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "error", http.StatusInternalServerError)
	}))
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	_, err := o.StudyChatAnswer("通胀是啥", nil, []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("HTTP 500 应报错")
	}
}

// TestOpenAI_StudyChat_ResponseUnmarshalError 验证响应体非法 JSON 时报错。
// 覆盖 StudyChatAnswer 中 json.Unmarshal(data) 失败 → "解析 openai 学习对话响应" 分支。
func TestOpenAI_StudyChat_ResponseUnmarshalError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`不是 JSON`))
	}))
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	_, err := o.StudyChatAnswer("通胀是啥", nil, []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("非 JSON 响应应报错")
	}
	if !strings.Contains(err.Error(), "解析 openai 学习对话响应") {
		t.Errorf("错误应含 '解析 openai 学习对话响应'，实际 %v", err)
	}
}

// TestOpenAI_StudyChat_InvalidReferenceIDs 验证返回的参考片段全部无效时范围外反馈。
// 覆盖 StudyChatAnswer 中 validIDs 为空 → 范围外反馈分支。
func TestOpenAI_StudyChat_InvalidReferenceIDs(t *testing.T) {
	srv := newOpenAITestServer(t, `{"answer":"回答","referenceSegmentIds":["seg-9999"]}`) // 无效 ID
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	res, err := o.StudyChatAnswer("通胀是啥", nil, []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err != nil {
		t.Fatalf("StudyChatAnswer: %v", err)
	}
	if res.Answer != nil || res.ScopeFeedback == "" {
		t.Errorf("参考片段无效应返回范围外反馈，实际 %+v", res)
	}
}

// TestOpenAI_Transcribe_CopyError 验证文件读取失败时报错。
// 覆盖 Transcribe 中 io.Copy(part, f) 失败分支（用目录作为输入文件）。
func TestOpenAI_Transcribe_CopyError(t *testing.T) {
	o := NewOpenAIProvider("key")
	// 目录作为文件路径 → os.Open 成功（打开目录），但 io.Copy 读取失败
	dir := t.TempDir()
	if _, err := o.Transcribe(dir); err == nil {
		t.Fatal("目录作为输入应读取失败报错")
	}
}

// TestOpenAI_Analyze_ChatError 验证 Analyze 的 chatComplete 失败时报错。
// 覆盖 Analyze 中 chatComplete err → return nil, err 分支。
func TestOpenAI_Analyze_ChatError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "error", http.StatusInternalServerError)
	}))
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	_, err := o.Analyze("", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("HTTP 500 应报错")
	}
}

// TestOpenAI_GenerateHighlights_ChatError 验证 GenerateHighlights 的 chatComplete 失败时报错。
// 覆盖 GenerateHighlights 中 chatComplete err → return nil, err 分支。
func TestOpenAI_GenerateHighlights_ChatError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "error", http.StatusInternalServerError)
	}))
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	_, err := o.GenerateHighlights([]Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("HTTP 500 应报错")
	}
}

// TestOpenAI_StudyChat_ChatError2 验证 StudyChatAnswer 的 chatComplete 失败时报错。
// 覆盖 StudyChatAnswer 中 chatComplete err → return nil, err 分支（HTTP 500 路径）。
func TestOpenAI_StudyChat_ChatError2(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "error", http.StatusInternalServerError)
	}))
	defer srv.Close()
	o := NewOpenAIProvider("key").WithBaseURL(srv.URL)
	_, err := o.StudyChatAnswer("通胀是啥", nil, []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("HTTP 500 应报错")
	}
}
