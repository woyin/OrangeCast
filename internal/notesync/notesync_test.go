package notesync

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/woyin/orangecast/internal/provider"
)

func sampleCard() (*provider.KnowledgeCard, []provider.Segment) {
	segs := []provider.Segment{{ID: "s1", Start: 12.4, End: 20, Text: "hello"}, {ID: "s2", Start: 30, End: 40, Text: "world"}}
	return &provider.KnowledgeCard{
		Quotes:    []provider.Quote{{Text: " verbatim line ", Citations: []string{"s2"}}, {Text: "  ", Citations: nil}},
		KeyPoints: []provider.KeyPoint{{Content: "Point", Description: "detail", Citations: []string{"s1"}}, {Content: "No cite"}},
	}, segs
}

func TestHighlights(t *testing.T) {
	card, segs := sampleCard()
	hs := Highlights(card, segs, "Ep", "Show", "https://oc.example/", "episode", "e1")
	if len(hs) != 3 {
		t.Fatalf("want 3 (blank quote skipped), got %d: %+v", len(hs), hs)
	}
	q := hs[0]
	if q.Text != "verbatim line" || q.Note != "" || q.Location != 30 || q.LocationType != "time_offset" ||
		q.SourceURL != "https://oc.example/sources/episode/e1?t=30.0#seg-s2" || q.Category != "podcasts" || q.Title != "Ep" || q.Author != "Show" {
		t.Errorf("quote: %+v", q)
	}
	k := hs[1]
	if k.Text != "Point：detail" || !strings.Contains(k.Note, "AI") || k.Location != 12 {
		t.Errorf("keypoint: %+v", k)
	}
	n := hs[2]
	if n.LocationType != "" || n.Location != 0 || n.SourceURL != "https://oc.example/sources/episode/e1" {
		t.Errorf("unresolvable citation should keep item without position: %+v", n)
	}
	long := Highlights(&provider.KnowledgeCard{Quotes: []provider.Quote{{Text: strings.Repeat("字", 9000)}}}, nil, "t", "", "http://x", "episode", "e")
	if got := len([]rune(long[0].Text)); got != maxTextRunes {
		t.Errorf("truncate to %d, got %d", maxTextRunes, got)
	}
}

func TestReadwisePush(t *testing.T) {
	var auths []string
	var sizes []int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Header.Get("Authorization"))
		var body struct{ Highlights []Highlight }
		_ = json.NewDecoder(r.Body).Decode(&body)
		sizes = append(sizes, len(body.Highlights))
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	hs := make([]Highlight, 250)
	for i := range hs {
		hs[i] = Highlight{Text: "t", Title: "T", SourceType: "orangecast", Category: "podcasts"}
	}
	res, err := (&Readwise{Token: "tok", Endpoint: ts.URL}).Push(context.Background(), hs)
	if err != nil || res.Sent != 250 || res.Batches != 3 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if len(sizes) != 3 || sizes[0] != 100 || sizes[2] != 50 || auths[0] != "Token tok" {
		t.Errorf("batches %v auths %v", sizes, auths)
	}
	if empty, err := (&Readwise{Token: "tok", Endpoint: ts.URL}).Push(context.Background(), nil); err != nil || empty.Sent != 0 || empty.Batches != 0 {
		t.Errorf("empty push: %+v %v", empty, err)
	}
}

func TestReadwisePushErrors(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Invalid token", http.StatusUnauthorized)
	}))
	defer bad.Close()
	hs := []Highlight{{Text: "t"}}
	if _, err := (&Readwise{Token: "", Endpoint: bad.URL}).Push(context.Background(), hs); err == nil || !strings.Contains(err.Error(), "READWISE_TOKEN") {
		t.Errorf("missing token: %v", err)
	}
	if res, err := (&Readwise{Token: "x", Endpoint: bad.URL}).Push(context.Background(), hs); err == nil || !strings.Contains(err.Error(), "401") || res.Sent != 0 {
		t.Errorf("401: %+v err=%v", res, err)
	}
	bad.Close()
	if _, err := (&Readwise{Token: "x", Endpoint: bad.URL}).Push(context.Background(), hs); err == nil {
		t.Error("unreachable should fail")
	}
}

// 同名来源不能互相覆盖：只有 frontmatter 标记为同一来源的文件可以更新。
func TestWriteObsidianSource(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vault", "OrangeCast")
	md := func(id, body string) string {
		return "---\ntitle: X\nsource_type: episode\nsource_id: " + id + "\n---\n# " + body + "\n"
	}
	p, err := WriteObsidianSource(dir, "episode", "ep-1", "../../etc/passwd: a/b?", md("ep-1", "A"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(p) != dir || strings.Contains(filepath.Base(p), "/") {
		t.Errorf("must stay inside dir: %s", p)
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), "# A") {
		t.Errorf("content %q", b)
	}
	// 同一来源重复导出：更新自己的文件，路径稳定。
	if p2, err := WriteObsidianSource(dir, "episode", "ep-1", "../../etc/passwd: a/b?", md("ep-1", "B")); err != nil || p2 != p {
		t.Fatalf("same source should update own file: %s vs %s err=%v", p2, p, err)
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), "# B") {
		t.Errorf("overwrite %q", b)
	}
	// 另一来源同名：另存为独立文件，原文件保持不变。
	pOther, err := WriteObsidianSource(dir, "episode", "ep-2", "../../etc/passwd: a/b?", md("ep-2", "OTHER"))
	if err != nil {
		t.Fatal(err)
	}
	if pOther == p {
		t.Fatalf("different source must not overwrite: %s", pOther)
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), "# B") {
		t.Errorf("原来源文件被改写：%q", b)
	}
	if b, _ := os.ReadFile(pOther); !strings.Contains(string(b), "# OTHER") {
		t.Errorf("其它来源内容 %q", b)
	}
	if again, err := WriteObsidianSource(dir, "episode", "ep-2", "../../etc/passwd: a/b?", md("ep-2", "OTHER2")); err != nil || again != pOther {
		t.Errorf("其它来源重复导出应稳定: %s vs %s err=%v", again, pOther, err)
	}
	// 用户自己写的同名笔记（没有 OrangeCast frontmatter）绝不覆盖。
	userNote := filepath.Join(dir, "我的人工笔记.md")
	if err := os.WriteFile(userNote, []byte("我自己的内容"), 0o644); err != nil {
		t.Fatal(err)
	}
	p3, err := WriteObsidianSource(dir, "episode", "ep-3", "我的人工笔记", md("ep-3", "N"))
	if err != nil {
		t.Fatal(err)
	}
	if p3 == userNote {
		t.Error("不能覆盖用户自己的同名笔记")
	}
	if b, _ := os.ReadFile(userNote); string(b) != "我自己的内容" {
		t.Errorf("用户笔记被改写：%q", b)
	}
	if _, err := WriteObsidianSource("  ", "episode", "ep-1", "t", "x"); err == nil {
		t.Error("empty dir must fail")
	}
	file := filepath.Join(t.TempDir(), "f")
	_ = os.WriteFile(file, nil, 0o644)
	if _, err := WriteObsidianSource(filepath.Join(file, "sub"), "episode", "ep-1", "t", "x"); err == nil {
		t.Error("mkdir under file must fail")
	}
	ro := t.TempDir()
	_ = os.Chmod(ro, 0o555)
	t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })
	if os.Geteuid() != 0 {
		if _, err := WriteObsidianSource(ro, "episode", "ep-1", "t", "x"); err == nil {
			t.Error("read-only dir must fail")
		}
	}
}

func TestSafeName(t *testing.T) {
	cases := map[string]string{"": "untitled", "...": "untitled", "a\x00b\n": "a-b", "A|B#C": "A-B-C", strings.Repeat("长", 200): strings.Repeat("长", 120)}
	for in, want := range cases {
		if got := safeName(in); got != want {
			t.Errorf("safeName(%q)=%q want %q", in, got, want)
		}
	}
}

func TestHighlightsWithPersonalAndNotionPush(t *testing.T) {
	card, segs := sampleCard()
	personal := []PersonalHighlight{
		{Kind: "snip", Text: "hello world", Note: "精选片段", Citations: []string{"s1"}},
		{Kind: "owner_reflection", Text: "我的个人推论", Citations: []string{"s2"}},
		{Kind: "source_note", Text: "原文补充摘记", Citations: []string{"s1"}},
		{Kind: "snip", Text: "   "},
	}
	hs := HighlightsWithPersonal(card, segs, "Ep", "Show", "https://oc.example", "episode", "e1", personal)
	if len(hs) != 6 {
		t.Fatalf("want 6 highlights (3 card + 3 personal), got %d", len(hs))
	}
	if !strings.Contains(hs[3].Note, "Snip 原文片段") || !strings.Contains(hs[4].Note, "个人理解笔记（非原文）") || !strings.Contains(hs[5].Note, "来源笔记") {
		t.Errorf("personal notes labels mismatch: %+v", hs[3:])
	}

	var gotAuth, gotVer string
	var blockCount int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotVer = r.Header.Get("Notion-Version")
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if ch, ok := payload["children"].([]any); ok {
			blockCount = len(ch)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"page-1","url":"https://notion.so/page-1"}`))
	}))
	defer ts.Close()

	nt := &Notion{Token: "secret_123", DatabaseID: "db_456", Endpoint: ts.URL}
	res, err := nt.PushPage(context.Background(), NotionPageInput{
		Title:     "Ep 1",
		SourceURL: "https://oc.example/sources/episode/e1",
		Summary:   "核心总结",
		Quotes:    []string{"金句一"},
		KeyPoints: []string{"要点一"},
		Snips:     []string{"片段一"},
		Notes:     []string{strings.Repeat("长笔记", 800)},
	})
	if err != nil || res.PageURL != "https://notion.so/page-1" || gotAuth != "Bearer secret_123" || gotVer == "" || blockCount < 5 || res.PageID != "page-1" || res.Blocks != res.Planned {
		t.Fatalf("Notion PushPage: res=%+v auth=%q blocks=%d err=%v", res, gotAuth, blockCount, err)
	}
	if res.Planned < 5 {
		t.Errorf("应包含来源回链、摘要、要点、金句、Snip 与笔记块，实际 %d", res.Planned)
	}
	if _, err := (&Notion{}).PushPage(context.Background(), NotionPageInput{Title: "T"}); err == nil {
		t.Error("missing Notion credentials should fail")
	}
	badTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad db", http.StatusBadRequest)
	}))
	defer badTS.Close()
	if _, err := (&Notion{Token: "t", DatabaseID: "d", Endpoint: badTS.URL}).PushPage(context.Background(), NotionPageInput{Title: "T"}); err == nil {
		t.Error("HTTP 400 from Notion should fail")
	}
}

// 个人条目必须带证据身份：Snip 跳到冻结快照证据页，个人理解仍用 ?ref= 且标为非原文。
func TestHighlightsPersonalEvidence(t *testing.T) {
	card, segs := sampleCard()
	hs := HighlightsWithPersonal(card, segs, "Ep", "", "https://oc.example", "episode", "e1", []PersonalHighlight{
		{Kind: "snip", Text: "冻结版本里的原文", Evidence: "转录快照 v1（历史；当前 v2）", SnapshotID: "snap-1", StartSeconds: 7},
		{Kind: "owner_reflection", Text: "我的理解", Citations: []string{"s2"}, Evidence: "来源版本 v3"},
	})
	if len(hs) != 5 {
		t.Fatalf("want 5（3 条卡片 + 2 条个人）, got %d", len(hs))
	}
	snip := hs[3]
	if snip.SourceURL != "https://oc.example/evidence/snap-1?t=7.0" || snip.Location != 7 || snip.LocationType != "time_offset" {
		t.Errorf("snip link: %+v", snip)
	}
	if !strings.Contains(snip.Note, "Snip 原文片段") || !strings.Contains(snip.Note, "转录快照 v1") {
		t.Errorf("snip note: %q", snip.Note)
	}
	ref := hs[4]
	if !strings.Contains(ref.Note, "非原文") || !strings.Contains(ref.Note, "来源版本 v3") || !strings.Contains(ref.SourceURL, "?ref=30.0") {
		t.Errorf("reflection: %+v", ref)
	}
}

// 429 必须按 Retry-After 重试，并在结果里给出真实重试次数；部分成功要保留已提交条数。
func TestReadwiseRetryAndPartialCommit(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	res, err := (&Readwise{Token: "tok", Endpoint: ts.URL, MaxRetries: 1, RetryBase: time.Millisecond}).Push(context.Background(), []Highlight{{Text: "a"}})
	if err != nil || res.Sent != 1 || res.Retries != 1 || calls != 2 {
		t.Fatalf("retry: res=%+v calls=%d err=%v", res, calls, err)
	}

	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Highlights []Highlight }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Highlights) > 0 && body.Highlights[0].Text == "bad" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer fail.Close()
	hs := make([]Highlight, 150)
	for i := range hs {
		hs[i] = Highlight{Text: "good"}
	}
	hs[100].Text = "bad" // 第二批首条触发 5xx
	res, err = (&Readwise{Token: "tok", Endpoint: fail.URL, MaxRetries: 1, RetryBase: time.Millisecond}).Push(context.Background(), hs)
	if err == nil || res.Sent != 100 || res.Retries != 1 {
		t.Fatalf("partial: res=%+v err=%v", res, err)
	}
	for _, want := range []string{"已提交 100/150 条", "已重试 1 次", "503"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误应包含 %q：%v", want, err)
		}
	}
}

// Notion 长文本与批量分页：超过 100 块用 PATCH 追加，不静默丢弃后面的笔记。
func TestNotionPaginatesAndKeepsLongContent(t *testing.T) {
	var mu sync.Mutex
	var creates, patches int
	var firstBatch int
	written := map[string]int{}
	var allText strings.Builder
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Children []map[string]any `json:"children"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		if r.Method == http.MethodPost {
			creates++
			firstBatch = len(payload.Children)
		} else {
			patches++
		}
		mu.Unlock()
		for _, block := range payload.Children {
			kind, _ := block["type"].(string)
			body, _ := block[kind].(map[string]any)
			rich, _ := body["rich_text"].([]any)
			for _, item := range rich {
				m, _ := item.(map[string]any)
				if text, ok := m["text"].(map[string]any); ok {
					if content, ok := text["content"].(string); ok {
						written[content]++
						allText.WriteString(content)
					}
				}
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"page-9","url":"https://notion.so/page-9"}`))
	}))
	defer ts.Close()

	notes := make([]string, 120)
	for i := range notes {
		notes[i] = "个人笔记-" + string(rune('A'+i%26)) + "-" + strconv.Itoa(i)
	}
	long := strings.Repeat("长", 5000)
	nt := &Notion{Token: "tok", DatabaseID: "db", Endpoint: ts.URL + "/v1/pages"}
	res, err := nt.PushPage(context.Background(), NotionPageInput{Title: "T", Notes: append(notes, long)})
	if err != nil {
		t.Fatal(err)
	}
	if creates != 1 || patches != 1 || firstBatch != 100 {
		t.Fatalf("creates=%d patches=%d first=%d", creates, patches, firstBatch)
	}
	if res.Planned != 122 || res.Blocks != 122 || res.PageURL != "https://notion.so/page-9" {
		t.Fatalf("res=%+v", res)
	}
	for _, n := range notes {
		if written[n] != 1 {
			t.Errorf("笔记 %q 未完整写入（%d）", n, written[n])
		}
	}
	if !strings.Contains(allText.String(), long) {
		t.Errorf("5000 字长文本必须按 1900 字分块完整写入，不能截断")
	}
}

// 分批追加失败时，错误必须保留已创建页面与已写入块数。
func TestNotionPartialAppendFailure(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"page-7","url":"https://notion.so/page-7"}`))
	}))
	defer ts.Close()
	notes := make([]string, 120)
	for i := range notes {
		notes[i] = "n" + strconv.Itoa(i)
	}
	res, err := (&Notion{Token: "tok", DatabaseID: "db", Endpoint: ts.URL + "/v1/pages"}).PushPage(context.Background(), NotionPageInput{Title: "T", Notes: notes})
	if err == nil {
		t.Fatal("追加失败应报错")
	}
	if res.PageURL != "https://notion.so/page-7" || res.Blocks != 100 || res.Planned != 121 {
		t.Errorf("res=%+v", res)
	}
	for _, want := range []string{"页面已新建", "https://notion.so/page-7", "100/121", "500"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误应包含 %q：%v", want, err)
		}
	}
}

// rtFunc 让测试在不连真实网络的前提下检查客户端实际使用的地址与请求头。
type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// 未配置 Endpoint 时必须使用官方地址；MaxRetries<0 与非法地址按拒绝处理。
func TestReadwiseDefaultEndpointAndRetryBounds(t *testing.T) {
	var gotURL, gotAuth string
	client := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		gotURL, gotAuth = r.URL.String(), r.Header.Get("Authorization")
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}
	res, err := (&Readwise{Token: "tok", Client: client}).Push(context.Background(), []Highlight{{Text: "t"}})
	if err != nil || res.Sent != 1 || res.Batches != 1 {
		t.Fatalf("默认配置推送: res=%+v err=%v", res, err)
	}
	if gotURL != readwiseEndpoint || gotAuth != "Token tok" {
		t.Errorf("未配置 Endpoint 时必须使用官方地址: url=%q auth=%q", gotURL, gotAuth)
	}

	var attempts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	if _, err := (&Readwise{Token: "tok", Endpoint: srv.URL, MaxRetries: -1, RetryBase: time.Millisecond}).Push(context.Background(), []Highlight{{Text: "t"}}); err == nil {
		t.Error("5xx 且未允许重试时应报错")
	}
	if attempts != 1 {
		t.Errorf("MaxRetries<0 应视为 0 次重试，实际请求 %d 次", attempts)
	}
	if res, err := (&Readwise{Token: "tok", Endpoint: "http://[::1]:namedport/hooks", MaxRetries: 1}).Push(context.Background(), []Highlight{{Text: "t"}}); err == nil || res.Sent != 0 {
		t.Errorf("非法 Endpoint 应报错而不是发请求: res=%+v err=%v", res, err)
	}
}

// 退避时长：基础间隔、指数封顶 5 秒、Retry-After 大于上限与小于基础间隔。
func TestRetryDelayBounds(t *testing.T) {
	if got := retryDelay(nil, 0, 500*time.Millisecond); got != 500*time.Millisecond {
		t.Errorf("首次退避应等于基础间隔: %v", got)
	}
	if got := retryDelay(nil, 4, time.Second); got != 5*time.Second {
		t.Errorf("指数退避必须封顶 5 秒: %v", got)
	}
	long := &http.Response{Header: http.Header{"Retry-After": []string{"10"}}}
	if got := retryDelay(long, 0, 500*time.Millisecond); got != 5*time.Second {
		t.Errorf("Retry-After 超过上限时必须截到 5 秒: %v", got)
	}
	short := &http.Response{Header: http.Header{"Retry-After": []string{"0"}}}
	if got := retryDelay(short, 1, 2*time.Second); got != 2*time.Second {
		t.Errorf("Retry-After 小于基础间隔时不得低于基础间隔: %v", got)
	}
}

func TestSleepStopsOnCancellation(t *testing.T) {
	if !sleep(context.Background(), time.Millisecond) {
		t.Error("上下文未取消时应等待完成")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if sleep(ctx, time.Hour) {
		t.Error("上下文已取消时不得继续等待")
	}
}

// 网络错误按 MaxRetries 重试，失败时保留重试次数与错误原因。
func TestReadwiseNetworkErrorRetriesThenReports(t *testing.T) {
	var calls int
	client := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("dial tcp 127.0.0.1:443: connect: connection refused")
	})}
	res, err := (&Readwise{Token: "tok", Endpoint: readwiseEndpoint, Client: client, MaxRetries: 1, RetryBase: time.Millisecond}).Push(context.Background(), []Highlight{{Text: "t"}})
	if err == nil || res.Retries != 1 || calls != 2 {
		t.Fatalf("网络错误应按 MaxRetries 重试一次: res=%+v calls=%d err=%v", res, calls, err)
	}
	for _, want := range []string{"第 1/1 批请求失败", "已提交 0/1 条", "重试 1 次", "connection refused"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误应包含 %q：%v", want, err)
		}
	}
}

// 退避期间取消上下文必须立即返回 context.Canceled，而不是等满退避时间。
func TestReadwiseBackoffReturnsOnCancel(t *testing.T) {
	cancelled := func(t *testing.T, r *Readwise) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			time.Sleep(100 * time.Millisecond)
			cancel()
		}()
		start := time.Now()
		if _, err := r.Push(ctx, []Highlight{{Text: "t"}}); !errors.Is(err, context.Canceled) {
			t.Fatalf("取消后应返回 context.Canceled: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("取消后不应等满退避: %v", elapsed)
		}
	}
	t.Run("network error", func(t *testing.T) {
		client := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			return nil, errors.New("dial error")
		})}
		cancelled(t, &Readwise{Token: "tok", Endpoint: readwiseEndpoint, Client: client, MaxRetries: 3, RetryBase: 10 * time.Second})
	})
	t.Run("retryable status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()
		cancelled(t, &Readwise{Token: "tok", Endpoint: srv.URL, MaxRetries: 3, RetryBase: 10 * time.Second})
	})
}

// 目标路径读取失败时必须报错，而不是继续尝试覆盖用户文件。
func TestWriteObsidianSourceUnreadableCandidate(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("loop.md", filepath.Join(dir, "loop.md")); err != nil {
		t.Fatal(err)
	}
	if p, err := WriteObsidianSource(dir, "episode", "ep-1", "loop", "x"); err == nil || p != "" {
		t.Errorf("无法读取同名文件时应报错: p=%q err=%v", p, err)
	}
}

// 全部候选名都被其它来源占用时必须拒绝，而不是覆盖别人的文件。
func TestWriteObsidianSourceRefusesWhenAllNamesTaken(t *testing.T) {
	dir := t.TempDir()
	base, suffix := "同名标题", "ep-777"
	names := []string{base + ".md", base + "-" + suffix + ".md"}
	for i := 2; i <= 20; i++ {
		names = append(names, base+"-"+suffix+"-"+strconv.Itoa(i)+".md")
	}
	for _, n := range names {
		body := "---\nsource_type: episode\nsource_id: other\n---\n" + n
		if err := os.WriteFile(filepath.Join(dir, n), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := WriteObsidianSource(dir, "episode", suffix, base, "新内容"); err == nil || !strings.Contains(err.Error(), "同名文件过多") {
		t.Fatalf("候选名全被占用时应拒绝覆盖: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, names[0])); !strings.Contains(string(b), names[0]) {
		t.Errorf("其它来源的文件被改写: %q", b)
	}
}

func TestShortSourceID(t *testing.T) {
	cases := map[string]string{
		"ep-123":       "ep-123",
		"abcdefghijkl": "abcdefgh",
		"中文来源":         "source",
		"":             "source",
	}
	for in, want := range cases {
		if got := shortSourceID(in); got != want {
			t.Errorf("shortSourceID(%q)=%q want %q", in, got, want)
		}
	}
}

// 未配置 Endpoint 时用官方页面地址；空标题与缺失 url 都有确定回落。
func TestNotionDefaultsAndIdentityFallbacks(t *testing.T) {
	var gotURL, gotTitle string
	client := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		gotURL = r.URL.String()
		var payload struct {
			Properties struct {
				Title struct {
					Title []struct {
						Text struct {
							Content string `json:"content"`
						} `json:"text"`
					} `json:"title"`
				} `json:"title"`
			} `json:"properties"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if len(payload.Properties.Title.Title) > 0 {
			gotTitle = payload.Properties.Title.Title[0].Text.Content
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"page-1"}`))}, nil
	})}
	res, err := (&Notion{Token: "tok", DatabaseID: "db", Client: client}).PushPage(context.Background(), NotionPageInput{})
	if err != nil {
		t.Fatal(err)
	}
	if gotURL != notionPagesEndpoint {
		t.Errorf("未配置 Endpoint 时必须使用官方地址: %q", gotURL)
	}
	if gotTitle != "OrangeCast 笔记" {
		t.Errorf("空标题应回落到默认标题: %q", gotTitle)
	}
	if res.PageID != "page-1" || res.PageURL != "page-1" || res.Planned != 0 || res.Blocks != 0 {
		t.Errorf("没有 url 时页面地址应回落到 id: %+v", res)
	}
}

// 请求失败、页面身份不可解析、缺少页面 ID 都必须显式报错。
func TestNotionRequestAndIdentityErrors(t *testing.T) {
	if _, err := (&Notion{Token: "tok", DatabaseID: "db", Endpoint: "http://[::1]:namedport/pages"}).PushPage(context.Background(), NotionPageInput{Title: "T"}); err == nil || !strings.Contains(err.Error(), "请求 Notion 失败") {
		t.Errorf("非法 Endpoint 应报请求失败: %v", err)
	}
	failing := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) { return nil, errors.New("boom") })}
	if _, err := (&Notion{Token: "tok", DatabaseID: "db", Client: failing}).PushPage(context.Background(), NotionPageInput{Title: "T"}); err == nil || !strings.Contains(err.Error(), "请求 Notion 失败") {
		t.Errorf("传输错误应包装为请求失败: %v", err)
	}
	empty := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}
	if _, err := (&Notion{Token: "tok", DatabaseID: "db", Client: empty}).PushPage(context.Background(), NotionPageInput{Title: "T"}); err == nil || !strings.Contains(err.Error(), "无法解析") {
		t.Errorf("空页面身份应报无法解析: %v", err)
	}
	if err := (&Notion{Token: "tok", DatabaseID: "db"}).appendChildren(context.Background(), &http.Client{}, "  ", nil); err == nil || !strings.Contains(err.Error(), "缺少页面 ID") {
		t.Errorf("缺少页面 ID 时必须拒绝追加: %v", err)
	}
	n := &Notion{Endpoint: notionPagesEndpoint}
	if err := n.appendChildren(context.Background(), failing, "page-1", nil); err == nil {
		t.Error("追加请求失败应返回错误")
	}
}

func TestChildrenEndpointDerivation(t *testing.T) {
	if got := (&Notion{}).childrenEndpoint("p/1"); got != notionBlocksEndpoint+"p%2F1"+"/children" {
		t.Errorf("未配置 Endpoint 时应使用官方块地址: %q", got)
	}
	n := &Notion{Endpoint: notionPagesEndpoint + "/"}
	if got := n.childrenEndpoint("page-1"); got != "https://api.notion.com/v1/blocks/page-1/children" {
		t.Errorf("页面地址应推出追加地址: %q", got)
	}
}

// 空片段不产生空 rich_text；没有内容时仍保留一个空文本块；切分边界保持确定。
func TestNotionRichAndSplitRunesEdges(t *testing.T) {
	rich := notionRich([]string{"", "x"})
	if len(rich) != 1 || rich[0]["text"].(map[string]any)["content"] != "x" {
		t.Errorf("空片段不应产生空 rich_text: %+v", rich)
	}
	if fallback := notionRich(nil); len(fallback) != 1 || fallback[0]["text"].(map[string]any)["content"] != "" {
		t.Errorf("没有内容时仍需一个空 rich_text: %+v", fallback)
	}
	if got := splitRunes("abc", 0); len(got) != 1 || got[0] != "abc" {
		t.Errorf("size<=0 应原样返回: %v", got)
	}
	if got := splitRunes("   ", 2); got != nil {
		t.Errorf("空白文本应返回 nil: %v", got)
	}
}
