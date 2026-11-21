package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGroq_Transcribe 验证 Groq 转录：multipart 上传 + 稳定 Segment ID 分配。
func TestGroq_Transcribe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/audio/transcriptions" {
			t.Errorf("路径应为 /audio/transcriptions，实际 %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"text":"主权财富基金改变全球投资","language":"zh","segments":[{"start":0,"end":5,"text":"主权财富基金改变全球投资"}]}`))
	}))
	defer srv.Close()

	g := NewGroqProvider("key").WithBaseURL(srv.URL)
	dir := t.TempDir()
	path := filepath.Join(dir, "audio.mp3")
	if err := os.WriteFile(path, []byte("fake-audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := g.Transcribe(path)
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if res.Text != "主权财富基金改变全球投资" {
		t.Errorf("文本错误: %q", res.Text)
	}
	if len(res.Segments) != 1 || res.Segments[0].ID != "seg-0001" {
		t.Errorf("应分配稳定 Segment ID seg-0001，实际 %+v", res.Segments)
	}
}

// TestGroq_Transcribe_HTTPError 验证转录服务端返回非 200 时报错。
func TestGroq_Transcribe_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad", http.StatusBadRequest)
	}))
	defer srv.Close()

	g := NewGroqProvider("key").WithBaseURL(srv.URL)
	dir := t.TempDir()
	path := filepath.Join(dir, "audio.mp3")
	if err := os.WriteFile(path, []byte("fake-audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Transcribe(path); err == nil {
		t.Fatal("转录 HTTP 400 应报错")
	}
}

// TestGroq_Transcribe_BadJSON 验证转录响应 JSON 非法时报错。
func TestGroq_Transcribe_BadJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`not-json`))
	}))
	defer srv.Close()

	g := NewGroqProvider("key").WithBaseURL(srv.URL)
	dir := t.TempDir()
	path := filepath.Join(dir, "audio.mp3")
	if err := os.WriteFile(path, []byte("fake-audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Transcribe(path); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
}

// TestGroq_Analyze 验证 Analyze 用假 chatCompleteFn 解析知识卡片。
func TestGroq_Analyze(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return `{"title":"通胀","summary":{"text":"概览","citations":["seg-0001"]},"keyPoints":[{"content":"要点","description":"d","citations":["seg-0001"]}],"chapters":[],"quotes":[],"tags":["经济"],"suggestedQuestions":[]}`, 200, nil
	}
	res, err := g.Analyze("", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀是物价上升"}})
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if res.Card.Title != "通胀" || len(res.Card.KeyPoints) != 1 {
		t.Errorf("卡片解析错误: %+v", res.Card)
	}
}

// TestGroq_ChatComplete_SchemaModeHTTP 验证 Analyze 走真实 HTTP（schema 模式）。
// 覆盖 chatComplete 中 jsonMode == "schema" 分支。
func TestGroq_ChatComplete_SchemaModeHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("路径应为 /chat/completions，实际 %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"choices":[{"message":{"content":"{\"title\":\"通胀\",\"summary\":{\"text\":\"概览\",\"citations\":[\"seg-0001\"]},\"keyPoints\":[{\"content\":\"要点\",\"citations\":[\"seg-0001\"]}],\"chapters\":[],\"quotes\":[]}"}}]}`))
	}))
	defer srv.Close()

	g := NewGroqProvider("key").WithBaseURL(srv.URL)
	res, err := g.Analyze("", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀是物价上升"}})
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if res.Card.Title != "通胀" {
		t.Errorf("卡片标题错误: %q", res.Card.Title)
	}
}

// TestGroq_ChatComplete_HTTPError 验证 chatComplete HTTP 非 200 时报错。
// 覆盖 chatComplete 中 code != 200 分支（经 Analyze 触发）。
func TestGroq_ChatComplete_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer srv.Close()

	g := NewGroqProvider("key").WithBaseURL(srv.URL)
	_, err := g.Analyze("", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("HTTP 400 应报错")
	}
	if !strings.Contains(err.Error(), "groq chat 失败 HTTP 400") {
		t.Errorf("错误应含 'groq chat 失败 HTTP 400'，实际 %v", err)
	}
}

// TestGroq_ChatComplete_ParseError 验证 chatComplete JSON 解析失败时报错。
// 覆盖 chatComplete 中 json.Unmarshal 失败分支。
func TestGroq_ChatComplete_ParseError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"choices":[{"message":{"content":"..."}}]`)) // 正常 choices
	}))
	defer srv.Close()

	g := NewGroqProvider("key").WithBaseURL(srv.URL)
	_, err := g.Analyze("", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	// Analyze 的 analyzeWindow 在 parseJSONLoose 失败时报错
	if err == nil {
		t.Fatal("无效卡片 JSON 应报错")
	}
}

// TestGroq_GenerateHighlights 验证高光生成解析 HighlightSet。
func TestGroq_GenerateHighlights(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return `{"highlights":[{"gist":"最值得听","citations":["seg-0001"]}]}`, 200, nil
	}
	hs, err := g.GenerateHighlights([]Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err != nil {
		t.Fatalf("GenerateHighlights: %v", err)
	}
	if len(hs.Highlights) != 1 || hs.Highlights[0].Gist != "最值得听" {
		t.Errorf("高光解析错误: %+v", hs)
	}
}

// TestGroq_Getters 验证 Name/WithModel/WithBaseURL。
func TestGroq_Getters(t *testing.T) {
	g := NewGroqProvider("key")
	if g.Name() != "groq" {
		t.Errorf("Name() = %q", g.Name())
	}
	m := g.WithModel("custom-model")
	if m.model != "custom-model" {
		t.Errorf("WithModel 未设置 model: %q", m.model)
	}
	b := g.WithBaseURL("http://localhost:9999")
	if b.base() != "http://localhost:9999" {
		t.Errorf("WithBaseURL 未生效: %q", b.base())
	}
	// 默认 base
	if g.base() != groqBaseURL {
		t.Errorf("默认 base 应 groqBaseURL，实际 %q", g.base())
	}
}

// TestGroq_EmptyTranscribe 验证空/无 segment 的高光生成报错。
func TestGroq_EmptyGenerateHighlights(t *testing.T) {
	g := NewGroqProvider("key")
	if _, err := g.GenerateHighlights(nil); err == nil {
		t.Error("空 segments 应报错")
	}
}

// TestGroq_Answer 验证 Groq Answer：RAG 检索 + 引用映射。
func TestGroq_Answer(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return `{"answer":"通胀是物价上升","cited":[0]}`, 200, nil
	}
	segs := []Segment{
		{ID: "seg-0001", Start: 0, End: 5, Text: "通胀是物价总水平持续上升"},
		{ID: "seg-0002", Start: 5, End: 10, Text: "主权财富基金改变投资格局"},
	}
	res, err := g.Answer("通胀是什么", segs)
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if res.Answer != "通胀是物价上升" {
		t.Errorf("答案错误: %q", res.Answer)
	}
	if len(res.Sources) == 0 {
		t.Error("应存在引用来源")
	}
}

// TestGroq_AnswerNoChunks 验证无相关片段时返回占位回答。
func TestGroq_AnswerNoChunks(t *testing.T) {
	g := NewGroqProvider("key")
	res, err := g.Answer("完全不相关的问题", nil)
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if res.Answer == "" {
		t.Error("应返回占位回答")
	}
}

// TestGroq_AnswerParseFallback 验证 Answer 输出非 JSON 时不给无来源结论。
// ADR-0008：无法解析出引用就没有可核验来源，答案必须为空，由上层按证据不足拒答。
func TestGroq_AnswerParseFallback(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return "这不是 JSON 内容", 200, nil
	}
	segs := []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}}
	res, err := g.Answer("通胀是什么", segs)
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if res.Answer != "" || len(res.Sources) != 0 || HasReliableSources(res) {
		t.Errorf("解析失败时不应给出无来源结论，实际 %+v", res)
	}
}

// TestGroq_Answer_NoValidCited 验证模型未引用或引用全部无效时不返回答案。
func TestGroq_Answer_NoValidCited(t *testing.T) {
	for _, payload := range []string{`{"answer":"没有引用的结论","cited":[]}`, `{"answer":"越界引用","cited":[99]}`} {
		g := NewGroqProvider("key")
		g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
			return payload, 200, nil
		}
		segs := []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀是物价上升"}}
		res, err := g.Answer("通胀是什么", segs)
		if err != nil {
			t.Fatalf("Answer: %v", err)
		}
		if res.Answer != "" || len(res.Sources) != 0 || HasReliableSources(res) {
			t.Errorf("无有效引用时不得给出结论（%s），实际 %+v", payload, res)
		}
	}
}

// TestGroq_AnswerCompleteError 验证 Answer 的 complete 失败时报错。
// 覆盖 Answer 中 complete err → return nil, err 分支。
func TestGroq_AnswerCompleteError(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return "", 0, errors.New("complete 失败")
	}
	_, err := g.Answer("通胀是什么", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("complete 失败应报错")
	}
}

// TestGroq_GenerateHighlightsCompleteError 验证 GenerateHighlights 的 complete 失败时报错。
// 覆盖 GenerateHighlights 中 complete err → return nil, err 分支。
func TestGroq_GenerateHighlightsCompleteError(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return "", 0, errors.New("complete 失败")
	}
	_, err := g.GenerateHighlights([]Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("complete 失败应报错")
	}
}

// TestGroq_ParaphraseCompleteError 验证 Paraphrase 的 complete 失败时报错。
// 覆盖 Paraphrase 中 complete err → return nil, err 分支。
func TestGroq_ParaphraseCompleteError(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return "", 0, errors.New("complete 失败")
	}
	_, err := g.Paraphrase("解释", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("complete 失败应报错")
	}
}

// TestGroq_GenerateHighlightsParseError 验证高光输出非 JSON 时报错。
// 覆盖 GenerateHighlights 中 "解析高光片段失败" 错误分支。
func TestGroq_GenerateHighlightsParseError(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return "bad output", 200, nil
	}
	segs := []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}}
	_, err := g.GenerateHighlights(segs)
	if err == nil {
		t.Fatal("高光输出非 JSON 应报错")
	}
	if !strings.Contains(err.Error(), "解析高光片段失败") {
		t.Errorf("错误应含 '解析高光片段失败'，实际 %v", err)
	}
}

// TestGroq_CheckReferenceNoSegments 验证无参考片段时返回"无参考片段"。
// 覆盖 CheckReference 中 len(referenceSegments)==0 分支。
func TestGroq_CheckReferenceNoSegments(t *testing.T) {
	g := NewGroqProvider("key")
	res, err := g.CheckReference("问题", "回答", nil)
	if err != nil {
		t.Fatalf("CheckReference: %v", err)
	}
	if res.Related || res.Reason != "无参考片段" {
		t.Errorf("无参考片段应返回 related=false+无参考片段，实际 %+v", res)
	}
}

// TestGroq_CheckReferenceParseFail 验证校验输出非 JSON 时保守拒绝。
// 覆盖 CheckReference 中 parseJSONLoose 失败分支。
func TestGroq_CheckReferenceParseFail(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return "not json", 200, nil
	}
	segs := []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}}
	res, err := g.CheckReference("问题", "回答", segs)
	if err != nil {
		t.Fatalf("CheckReference: %v", err)
	}
	if res.Related || res.Reason != "校验解析失败，保守拒绝" {
		t.Errorf("解析失败应保守拒绝，实际 %+v", res)
	}
}

// TestGroq_Paraphrase 验证 Paraphrase 返回重新讲解文本与参考片段 ID。
func TestGroq_Paraphrase(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return "通胀就是货币购买力下降，用买房举例…", 200, nil
	}
	res, err := g.Paraphrase("解释通胀", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀是物价上升"}})
	if err != nil {
		t.Fatalf("Paraphrase: %v", err)
	}
	if res.Text == "" {
		t.Error("应返回讲解文本")
	}
	if len(res.ReferenceSegmentIDs) != 1 || res.ReferenceSegmentIDs[0] != "seg-0001" {
		t.Errorf("参考片段 ID 错误: %v", res.ReferenceSegmentIDs)
	}
}

// TestGroq_ParaphraseNoRef 验证无参考片段报错。
func TestGroq_ParaphraseNoRef(t *testing.T) {
	g := NewGroqProvider("key")
	if _, err := g.Paraphrase("q", nil); err == nil {
		t.Error("无参考片段应报错")
	}
}

// TestGroq_StudyChatAnswer 验证学习对话返回回答与参考片段。
func TestGroq_StudyChatAnswer(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return `{"answer":"通胀就是货币购买力下降","referenceSegmentIds":["seg-0001"]}`, 200, nil
	}
	res, err := g.StudyChatAnswer("通胀是啥", nil, []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀是物价上升"}})
	if err != nil {
		t.Fatalf("StudyChatAnswer: %v", err)
	}
	if res.Answer == nil || res.Answer.Content != "通胀就是货币购买力下降" {
		t.Errorf("回答错误: %+v", res.Answer)
	}
}

// TestGroq_StudyChatNoCandidates 验证无候选片段时返回 scope 反馈。
func TestGroq_StudyChatNoCandidates(t *testing.T) {
	g := NewGroqProvider("key")
	res, err := g.StudyChatAnswer("q", nil, nil)
	if err != nil {
		t.Fatalf("StudyChatAnswer: %v", err)
	}
	if res.ScopeFeedback == "" {
		t.Error("应返回 scope 反馈")
	}
}

// TestGroq_ChatComplete 验证 chatComplete 实际 HTTP 路径（/chat/completions）。
func TestGroq_ChatComplete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("路径应为 /chat/completions，实际 %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"choices":[{"message":{"content":"{\"answer\":\"通胀是物价上升\"}"}}]}`))
	}))
	defer srv.Close()

	g := NewGroqProvider("key").WithBaseURL(srv.URL)
	content, code, err := g.chatComplete([]map[string]string{{"role": "user", "content": "hi"}}, "object")
	if err != nil {
		t.Fatalf("chatComplete: %v", err)
	}
	if code != http.StatusOK {
		t.Errorf("应 200，实际 %d", code)
	}
	if content == "" {
		t.Error("应返回 message content")
	}
}

// TestGroq_ChatCompleteHTTPError 验证非 200 返回错误（4xx 不触发重试）。
func TestGroq_ChatCompleteHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer srv.Close()

	g := NewGroqProvider("key").WithBaseURL(srv.URL)
	if _, code, err := g.chatComplete(nil, "object"); err == nil {
		t.Fatalf("429 应报错，code=%d", code)
	} else if code != http.StatusBadRequest {
		t.Errorf("应返回 400，实际 %d", code)
	}
}

// TestGroq_ChatCompleteEmptyChoices 验证空 choices 报错。
func TestGroq_ChatCompleteEmptyChoices(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"choices":[]}`))
	}))
	defer srv.Close()

	g := NewGroqProvider("key").WithBaseURL(srv.URL)
	if _, _, err := g.chatComplete(nil, ""); err == nil {
		t.Fatal("空 choices 应报错")
	}
}

// TestGroqWaitBetweenAnalysisWindows 验证 sleepFn 注入时被调用（不实际 sleep）。
func TestGroqWaitBetweenAnalysisWindows(t *testing.T) {
	called := 0
	g := NewGroqProvider("key")
	g.sleepFn = func(d time.Duration) { called++ }
	g.waitBetweenAnalysisWindows()
	if called != 1 {
		t.Errorf("sleepFn 应被调用 1 次，实际 %d", called)
	}
}

// TestGroqComplete_RealHTTPPath 验证未注入 chatCompleteFn 时 complete 走真实 HTTP 路径。
func TestGroqComplete_RealHTTPPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"choices":[{"message":{"content":"真实回答"}}]}`))
	}))
	defer srv.Close()

	g := NewGroqProvider("key").WithBaseURL(srv.URL)
	content, code, err := g.complete([]map[string]string{{"role": "user", "content": "hi"}}, "")
	if err != nil {
		t.Fatalf("complete 真实路径: %v", err)
	}
	if code != http.StatusOK {
		t.Errorf("应 200，实际 %d", code)
	}
	if content != "真实回答" {
		t.Errorf("应返回消息内容，实际 %q", content)
	}
}

// TestGroq_AnalyzeEmptySegments 验证空 Segment 列表时报错。
// 覆盖 Analyze 中 "无法分析空转录稿" 分支。
func TestGroq_AnalyzeEmptySegments(t *testing.T) {
	g := NewGroqProvider("key")
	_, err := g.Analyze("", nil)
	if err == nil {
		t.Fatal("空 segments 应报错")
	}
	if !strings.Contains(err.Error(), "无法分析空转录稿") {
		t.Errorf("错误应含 '无法分析空转录稿'，实际 %v", err)
	}
}

// TestGroq_SplitAnalysisWindows_ZeroBudget 验证 charBudget<=0 时返回 nil。
// 覆盖 splitAnalysisWindows 中 charBudget <= 0 → return nil 分支。
func TestGroq_SplitAnalysisWindows_ZeroBudget(t *testing.T) {
	segs := []Segment{{ID: "s1", Start: 0, End: 5, Text: "x"}}
	if got := splitAnalysisWindows(segs, 0); got != nil {
		t.Errorf("charBudget<=0 应返回 nil，实际 %+v", got)
	}
}

// TestGroq_AnalyzeWindowParseError 验证 analyzeWindow 输出非 JSON 时报错。
// 覆盖 analyzeWindow 中 "解析 KnowledgeCard 失败" 分支。
func TestGroq_AnalyzeWindowParseError(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return "not json", 200, nil
	}
	_, _, _, err := g.analyzeWindow([]Segment{{ID: "s1", Start: 0, End: 5, Text: "x"}})
	if err == nil {
		t.Fatal("非 JSON 输出应报错")
	}
	if !strings.Contains(err.Error(), "解析 KnowledgeCard 失败") {
		t.Errorf("错误应含 '解析 KnowledgeCard 失败'，实际 %v", err)
	}
}

// TestGroq_StudyChat_AssistantHistory 验证历史中含 assistant 消息时角色映射。
// 覆盖 StudyChatAnswer 中 m.Role == "assistant" → role = "assistant" 分支。
func TestGroq_StudyChat_AssistantHistory(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return `{"answer":"回答","referenceSegmentIds":["seg-0001"]}`, 200, nil
	}
	history := []StudyChatMessage{
		{Role: "user", Content: "问题"},
		{Role: "assistant", Content: "回答"},
	}
	res, err := g.StudyChatAnswer("追问", history, []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err != nil {
		t.Fatalf("StudyChatAnswer: %v", err)
	}
	if res.Answer == nil {
		t.Error("应生成回答")
	}
}

// TestGroq_StudyChat_CompleteError 验证 complete 失败时报错。
// 覆盖 StudyChatAnswer 中 complete err → return nil, err 分支。
func TestGroq_StudyChat_CompleteError(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return "", 0, errors.New("complete 失败")
	}
	_, err := g.StudyChatAnswer("通胀是啥", nil, []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("complete 失败应报错")
	}
}

// TestGroq_StudyChat_ParseError 验证输出非 JSON 时报错。
// 覆盖 StudyChatAnswer 中 "解析 StudyChat 输出失败" 分支。
func TestGroq_StudyChat_ParseError(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return "not json", 200, nil
	}
	_, err := g.StudyChatAnswer("通胀是啥", nil, []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("非 JSON 输出应报错")
	}
	if !strings.Contains(err.Error(), "解析 StudyChat 输出失败") {
		t.Errorf("错误应含 '解析 StudyChat 输出失败'，实际 %v", err)
	}
}

// TestGroq_ChatComplete_PostJSONError 验证 chatComplete 的 postJSON 网络错误时报错。
// 覆盖 chatComplete 中 postJSON err → return "", code, err 分支。
func TestGroq_ChatComplete_PostJSONError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // 关闭服务器 → 连接失败

	g := NewGroqProvider("key").WithBaseURL(url)
	_, _, err := g.chatComplete([]map[string]string{{"role": "user", "content": "hi"}}, "object")
	if err == nil {
		t.Fatal("连接失败应报错")
	}
}

// TestGroq_CheckReference_CompleteError 验证 CheckReference 的 complete 失败时报错。
// 覆盖 CheckReference 中 complete err → return ReferenceCheckResult{}, err 分支。
func TestGroq_CheckReference_CompleteError(t *testing.T) {
	g := NewGroqProvider("key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		return "", 0, errors.New("complete 失败")
	}
	_, err := g.CheckReference("问题", "回答", []Segment{{ID: "seg-0001", Start: 0, End: 5, Text: "通胀"}})
	if err == nil {
		t.Fatal("complete 失败应报错")
	}
}

// TestGroq_ChatComplete_SchemaMode 验证 chatComplete 的 schema 模式分支。
// 覆盖 chatComplete 中 jsonMode == "schema" 分支（直接调用私有方法）。
func TestGroq_ChatComplete_SchemaMode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 验证请求带 response_format json_schema
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "json_schema") {
			t.Errorf("schema 模式应带 json_schema response_format，实际 %s", string(body))
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	g := NewGroqProvider("key").WithBaseURL(srv.URL)
	content, _, err := g.chatComplete([]map[string]string{{"role": "user", "content": "hi"}}, "schema")
	if err != nil {
		t.Fatalf("chatComplete(schema): %v", err)
	}
	if content != "ok" {
		t.Errorf("content 应为 ok，实际 %q", content)
	}
}

// TestGroq_Transcribe_NetworkError 验证转录网络错误时报错。
// 覆盖 Transcribe 中 "groq 转录请求" 分支（连接失败）。
func TestGroq_Transcribe_NetworkError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // 连接失败

	g := NewGroqProvider("key").WithBaseURL(url)
	dir := t.TempDir()
	path := filepath.Join(dir, "audio.mp3")
	os.WriteFile(path, []byte("fake-audio"), 0o644)
	_, err := g.Transcribe(path)
	if err == nil {
		t.Fatal("连接失败应报错")
	}
}

// TestAnalyzeWindowTPMRetry D03/V02：免费档分钟级 TPM 429 时整窗等待后重试；
// 非 429 错误立即失败。
func TestAnalyzeWindowTPMRetry(t *testing.T) {
	calls := 0
	g := NewGroqProvider("test-key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		calls++
		if calls <= 2 {
			return "", 429, fmt.Errorf("groq chat 失败 HTTP 429")
		}
		return `{"title":"t","summary":{"text":"s","citations":["seg-0001"]},"keyPoints":[],"chapters":[],"quotes":[],"tags":[],"suggestedQuestions":[]}`, 200, nil
	}
	var sleeps []time.Duration
	g.sleepFn = func(d time.Duration) { sleeps = append(sleeps, d) }
	seg := []Segment{{ID: "seg-0001", Start: 0, End: 1, Text: "内容"}}
	res, err := g.Analyze("内容", seg)
	if err != nil {
		t.Fatalf("429 后应重试成功: %v", err)
	}
	if res.Card == nil || res.Card.Title != "t" {
		t.Fatalf("卡片应生成: %+v", res.Card)
	}
	if calls != 3 {
		t.Fatalf("应调用 3 次（2 次 429 + 1 次成功），实际 %d", calls)
	}
	if len(sleeps) < 2 {
		t.Fatalf("应至少等待 2 次 TPM 窗口: %v", sleeps)
	}
	longWait := false
	for _, d := range sleeps {
		if d >= 60*time.Second {
			longWait = true
		}
	}
	if !longWait {
		t.Fatalf("应包含 ≥60s 的 TPM 等待: %v", sleeps)
	}
}

// TestAnalyzeWindowNon429FailsFast 非 429 错误不做 TPM 重试。
func TestAnalyzeWindowNon429FailsFast(t *testing.T) {
	calls := 0
	g := NewGroqProvider("test-key")
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		calls++
		return "", 400, fmt.Errorf("groq chat 失败 HTTP 400")
	}
	g.sleepFn = func(time.Duration) {}
	_, err := g.Analyze("内容", []Segment{{ID: "seg-0001", Start: 0, End: 1, Text: "内容"}})
	if err == nil {
		t.Fatal("400 应立即失败")
	}
	if calls != 1 {
		t.Fatalf("非 429 不应重试，实际调用 %d 次", calls)
	}
}

// 转录服务返回说话人标签时原样透传；没有时保持为空且不进入序列化结果。
func TestGroq_Transcribe_PassesThroughSpeaker(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"text":"a b","segments":[{"start":0,"end":1,"text":"a","speaker":" SPEAKER_00 "},{"start":1,"end":2,"text":"b"}]}`))
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "a.mp3")
	os.WriteFile(path, []byte("x"), 0o644)
	res, err := NewGroqProvider("key").WithBaseURL(srv.URL).Transcribe(path)
	if err != nil {
		t.Fatal(err)
	}
	if res.Segments[0].Speaker != "SPEAKER_00" || res.Segments[1].Speaker != "" {
		t.Errorf("speaker: %+v", res.Segments)
	}
	b0, _ := json.Marshal(res.Segments[0])
	b1, _ := json.Marshal(res.Segments[1])
	if !strings.Contains(string(b0), `"speaker":"SPEAKER_00"`) || strings.Contains(string(b1), "speaker") {
		t.Errorf("序列化: %s %s", b0, b1)
	}
}

// TestGroq_AnalyzeMultiWindowPreservesChaptersQuotesMentions 验证多窗口归并后保留章节、金句、提及物与问题，且通过 ValidateCard。
func TestGroq_AnalyzeMultiWindowPreservesChaptersQuotesMentions(t *testing.T) {
	var segs []Segment
	for i := 1; i <= 20; i++ {
		segs = append(segs, Segment{
			ID:    fmt.Sprintf("seg-%04d", i),
			Start: float64(i * 10),
			End:   float64(i*10 + 9),
			Text:  fmt.Sprintf("第%d段讨论长期复利与证据核验方法论以及系统架构演进实践经验分享，这里包含充足长度以触发多窗口切分机制。", i) + strings.Repeat("架构演进与核验细节说明", 30),
		})
	}
	callIdx := 0
	g := NewGroqProvider("test-key")
	g.sleepFn = func(time.Duration) {}
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		callIdx++
		if strings.Contains(messages[0]["content"], "播客内容编辑") {
			return `{"title":"整集归并标题","summary":{"text":"归并摘要","citations":["seg-0001","seg-0018"]},"keyPoints":[{"content":"归并要点","description":"说明","citations":["seg-0001","seg-0018"]}],"chapters":[],"quotes":[],"tags":[]}`, 200, nil
		}
		cite := "seg-0001"
		quote := "第1段讨论长期复利与证据核验方法论"
		if callIdx > 1 {
			cite = "seg-0018"
			quote = "第18段讨论长期复利与证据核验方法论"
		}
		return fmt.Sprintf(`{"title":"窗口标题","summary":{"text":"窗口摘要","citations":[%q]},"keyPoints":[{"content":"要点","description":"d","citations":[%q]}],"chapters":[{"title":"章节","gist":"g","citations":[%q]}],"quotes":[{"text":%q,"citations":[%q]}],"mentions":[{"name":"《反脆弱》","kind":"book","note":"提及书籍","citations":[%q]}],"tags":["复利"],"suggestedQuestions":["如何核验？"]}`, cite, cite, cite, quote, cite, cite), 200, nil
	}
	res, err := g.Analyze("", segs)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(res.Card.Chapters) < 2 || len(res.Card.Quotes) < 2 || len(res.Card.Mentions) != 1 || len(res.Card.SuggestedQuestions) != 1 || len(res.Card.Tags) != 1 {
		t.Fatalf("多窗口归并丢失字段: %+v", res.Card)
	}
	// 归并真正控制要点上限：即使归并模型输出超额，整集卡片也不得超过上限。
	if len(res.Card.KeyPoints) > knowledgeCardMaxKeyPoints {
		t.Fatalf("整集要点上限应为 %d，实际 %d", knowledgeCardMaxKeyPoints, len(res.Card.KeyPoints))
	}
	if _, err := ValidateCard(res.Card, segs); err != nil {
		t.Fatalf("归并后的卡片必须通过 ValidateCard: %v", err)
	}
}

// TestGroq_WindowCoverageReachesLastWindow 验证高光与练习问题在超长节目上
// 调用每个窗口（含节目后半段），并在全部窗口完成后才裁剪数量。
func TestGroq_WindowCoverageReachesLastWindow(t *testing.T) {
	var segs []Segment
	for i := 1; i <= 40; i++ {
		segs = append(segs, Segment{
			ID:    fmt.Sprintf("seg-%04d", i),
			Start: float64(i * 60),
			End:   float64(i*60 + 55),
			Text:  strings.Repeat("超长节目后半段也必须被高光与练习问题覆盖。", 30),
		})
	}
	windows := splitAnalysisWindows(segs, longTaskWindowCharBudget)
	if len(windows) < 3 {
		t.Fatalf("夹具应产生至少 3 个窗口，实际 %d", len(windows))
	}
	lastSeg := windows[len(windows)-1][len(windows[len(windows)-1])-1].ID

	g := NewGroqProvider("test-key")
	g.sleepFn = func(time.Duration) {}
	highlightCalls, practiceCalls := 0, 0
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		user := messages[1]["content"]
		if strings.Contains(user, "高光区间") {
			highlightCalls++
			ids := segmentIDsIn(user)
			return fmt.Sprintf(`{"highlights":[{"gist":"高光%d","citations":[%q]}]}`, highlightCalls, ids[len(ids)-1]), 200, nil
		}
		practiceCalls++
		ids := segmentIDsIn(user)
		return fmt.Sprintf(`{"items":[{"question":"问题%d","citations":[%q],"answerHint":"提示"}]}`, practiceCalls, ids[len(ids)-1]), 200, nil
	}

	hs, err := g.GenerateHighlights(segs)
	if err != nil {
		t.Fatalf("GenerateHighlights: %v", err)
	}
	if highlightCalls != len(windows) {
		t.Fatalf("高光必须调用全部 %d 个窗口，实际 %d", len(windows), highlightCalls)
	}
	if len(hs.Highlights) != min(len(windows), highlightMaxItems) {
		t.Fatalf("高光数量应受上限控制且覆盖全部窗口: %d / %d", len(hs.Highlights), len(windows))
	}
	foundLast := false
	for _, h := range hs.Highlights {
		if len(h.Citations) == 1 && h.Citations[0] == lastSeg {
			foundLast = true
		}
	}
	if !foundLast {
		t.Fatalf("高光结果必须包含末窗片段 %s: %+v", lastSeg, hs.Highlights)
	}

	ps, err := g.ReviewQuestions(segs, 6)
	if err != nil {
		t.Fatalf("ReviewQuestions: %v", err)
	}
	if practiceCalls != len(windows) {
		t.Fatalf("练习问题必须调用全部 %d 个窗口，实际 %d", len(windows), practiceCalls)
	}
	if len(ps.Items) != 6 {
		t.Fatalf("练习问题应受 limit 控制，实际 %d", len(ps.Items))
	}
}

// segmentIDsIn 从提示文本中按出现顺序提取片段 ID。
func segmentIDsIn(text string) []string {
	var ids []string
	for i := 0; i < len(text); i++ {
		if !strings.HasPrefix(text[i:], "[seg-") {
			continue
		}
		end := strings.IndexByte(text[i:], ']')
		if end < 0 {
			break
		}
		ids = append(ids, text[i+1:i+end])
		i += end
	}
	return ids
}

// TestGroq_WindowedHighlightsAndReviewQuestions 验证超长节目高光与练习题自动分窗与去重。
func TestGroq_WindowedHighlightsAndReviewQuestions(t *testing.T) {
	var segs []Segment
	for i := 1; i <= 30; i++ {
		segs = append(segs, Segment{
			ID:    fmt.Sprintf("seg-%04d", i),
			Start: float64(i * 10),
			End:   float64(i*10 + 9),
			Text:  strings.Repeat("超长节目转录内容用于覆盖多窗口高光与练习问题提取逻辑。", 22),
		})
	}
	g := NewGroqProvider("test-key")
	g.sleepFn = func(time.Duration) {}
	winCalls := 0
	g.chatCompleteFn = func(messages []map[string]string, jsonMode string) (string, int, error) {
		winCalls++
		if strings.Contains(messages[1]["content"], "高光区间") {
			c := fmt.Sprintf("seg-%04d", winCalls)
			return fmt.Sprintf(`{"highlights":[{"gist":"高光","citations":[%q]}]}`, c), 200, nil
		}
		return fmt.Sprintf(`{"items":[{"question":"问题%d","citations":["seg-0001"],"answerHint":"提示"}]}`, winCalls), 200, nil
	}
	hs, err := g.GenerateHighlights(segs)
	if err != nil || len(hs.Highlights) < 2 {
		t.Fatalf("多窗口高光异常: %+v %v", hs, err)
	}
	ps, err := g.ReviewQuestions(segs, 4)
	if err != nil || len(ps.Items) < 2 {
		t.Fatalf("多窗口练习题异常: %+v %v", ps, err)
	}
}
