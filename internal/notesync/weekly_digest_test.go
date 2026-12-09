package notesync

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBuildWeeklyDigestMarkdown(t *testing.T) {
	in := WeeklyDigestInput{
		WindowDays: 7, Since: time.Date(2026, 3, 1, 7, 0, 0, 0, time.UTC),
		GeneratedAt: time.Date(2026, 3, 8, 8, 0, 0, 0, time.FixedZone("local", 3600)),
		PublicURL:   "https://pod.example/",
		Snips: []WeeklySnipItem{
			{SourceTitle: "试听 [甲]", Text: "原文一\r\n# 原文二", Note: "片段自己的备注", CitationURL: "/evidence/abc?t=7.0"},
			{SourceTitle: "另一集", Text: " "},
		},
		Notes:    []WeeklyNoteItem{{Text: "个人思考", URL: "/notes/1/history"}, {Text: " "}},
		Articles: []WeeklyArticleItem{{Title: "通过的文章", URL: "https://articles.example/a(b)"}, {Title: "无链接的文章"}},
	}
	got := BuildWeeklyDigestMarkdown(in)
	parts := strings.Split(got, "\n## ")
	if len(parts) != 4 {
		t.Fatalf("want header and three sections, got %q", got)
	}
	for i, want := range [][]string{
		{"最近 7 天 · 2026-03-01 07:00:00 至 2026-03-08 07:00:00（UTC）"},
		{"随听片段（原文引用）", `试听 \[甲\]`, "[回听与核对原文](<https://pod.example/evidence/abc?t=7.0>)", "> 原文一\n> \\# 原文二", "快照原文不可用"},
		{"个人理解与反思", "个人记录（非原文）", "片段自己的备注", "个人思考", "https://pod.example/notes/1/history"},
		{"通过审校的知识文章", "[通过的文章](<https://articles.example/a(b)>)", "- 无链接的文章"},
	} {
		for _, fragment := range want {
			if !strings.Contains(parts[i], fragment) {
				t.Errorf("section %d missing %q in %q", i, fragment, parts[i])
			}
		}
	}
	if strings.Contains(parts[1], "备注") || strings.Contains(parts[1], "个人思考") || got != BuildWeeklyDigestMarkdown(in) {
		t.Fatalf("unexpected content or nondeterministic output: %q", got)
	}
	for _, want := range []string{"无片段。", "无个人记录。", "无文章。"} {
		if !strings.Contains(BuildWeeklyDigestMarkdown(WeeklyDigestInput{}), want) {
			t.Errorf("empty digest missing %q", want)
		}
	}
}

func TestWeeklyDigestReadwiseHighlights(t *testing.T) {
	in := WeeklyDigestInput{
		PublicURL: "https://pod.example/",
		Snips: []WeeklySnipItem{
			{SourceTitle: "节目", Text: " 第一段 ", Note: " 备注 ", CitationURL: "/evidence/x?t=7.5", StartSeconds: 7.5},
			{SourceTitle: "节目", Text: strings.Repeat("字", maxTextRunes+1), CitationURL: "https://pod.example/evidence/y?t=0"},
			{Text: " ", Note: "没有原文的备注"},
		},
		Notes:    []WeeklyNoteItem{{Text: " 我的笔记 ", URL: "/notes/a/history"}, {}},
		Articles: []WeeklyArticleItem{{Title: "文章", URL: "/knowledge-articles/a"}},
	}
	want := []ReadwiseHighlight{
		{Text: "第一段", Title: "节目", Note: "随听片段（原文引用） · 个人备注（非原文）：备注", SourceURL: "https://pod.example/evidence/x?t=7.5", SourceType: "orangecast", Category: "podcasts", Location: 7, LocationType: "time_offset"},
		{Text: strings.Repeat("字", maxTextRunes), Title: "节目", Note: "随听片段（原文引用）", SourceURL: "https://pod.example/evidence/y?t=0", SourceType: "orangecast", Category: "podcasts", LocationType: "time_offset"},
		{Text: "我的笔记", Title: "每周学习摘要", Note: "个人笔记（非原文）", SourceURL: "https://pod.example/notes/a/history", SourceType: "orangecast", Category: "articles"},
	}
	if got := WeeklyDigestReadwiseHighlights(in); !reflect.DeepEqual(got, want) {
		t.Errorf("unexpected highlights: %d highlights", len(got))
	}
	if got := WeeklyDigestReadwiseHighlights(WeeklyDigestInput{}); len(got) != 0 {
		t.Errorf("empty digest returned highlights: %+v", got)
	}
}

func TestWriteWeeklyDigestToObsidian(t *testing.T) {
	root := t.TempDir()
	vault := filepath.Join(root, "nested", "vault")
	filename := "weekly.md"
	path := filepath.Join(vault, filename)
	for _, content := range []string{"# 原文", "# 更新"} {
		got, err := WriteWeeklyDigestToObsidian(vault, filename, content)
		if err != nil || got != path {
			t.Fatalf("write returned %q, %v", got, err)
		}
		body, err := os.ReadFile(path)
		if err != nil || string(body) != content {
			t.Fatalf("read returned %q, %v", body, err)
		}
	}
	for _, name := range []string{"", " ", ".", "..", "../bad.md", "dir/a.md", `dir\a.md`, "x..md", "C:a.md", "a\x00.md"} {
		if got, err := WriteWeeklyDigestToObsidian(vault, name, "text"); err == nil || got != "" {
			t.Errorf("accepted unsafe name %q: %q, %v", name, got, err)
		}
	}
	if _, err := WriteWeeklyDigestToObsidian(" ", filename, "text"); err == nil {
		t.Error("accepted empty vault")
	}
	if _, err := WriteWeeklyDigestToObsidian(path, filename, "text"); err == nil {
		t.Error("accepted a file as vault")
	}
	if err := os.Mkdir(filepath.Join(vault, "occupied.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteWeeklyDigestToObsidian(vault, "occupied.md", "text"); err == nil {
		t.Error("replaced an existing directory")
	}
	if entries, err := os.ReadDir(vault); err != nil || len(entries) != 2 {
		t.Errorf("unexpected vault contents after writes: %v, %v", entries, err)
	}
}
