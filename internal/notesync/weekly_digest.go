package notesync

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// WeeklyDigestInput contains the saved learning materials for a digest window.
// Items are rendered in input order. The caller chooses the time window and item order.
type WeeklyDigestInput struct {
	WindowDays  int
	Since       time.Time
	GeneratedAt time.Time
	PublicURL   string
	Snips       []WeeklySnipItem
	Notes       []WeeklyNoteItem
	Articles    []WeeklyArticleItem
}

// WeeklySnipItem describes a saved clip and its frozen transcript evidence.
// CitationURL can be relative to PublicURL. An empty Text means the evidence is unavailable.
type WeeklySnipItem struct {
	SourceTitle  string
	Text         string
	Note         string
	CitationURL  string
	StartSeconds float64
}

// WeeklyNoteItem contains an owner's own writing and an optional link back to the note.
type WeeklyNoteItem struct {
	Text string
	URL  string
}

// WeeklyArticleItem contains the title and link of a reviewed knowledge article.
type WeeklyArticleItem struct {
	Title string
	URL   string
}

// ReadwiseHighlight is the highlight payload accepted by Readwise.Push.
type ReadwiseHighlight = Highlight

// BuildWeeklyDigestMarkdown renders a deterministic digest with separate sections
// for transcript quotes, personal writing, and reviewed articles.
func BuildWeeklyDigestMarkdown(in WeeklyDigestInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 每周学习摘要\n\n最近 %d 天 · %s 至 %s（UTC）\n", in.WindowDays,
		in.Since.UTC().Format(time.DateTime), in.GeneratedAt.UTC().Format(time.DateTime))
	b.WriteString("\n## 随听片段（原文引用）\n\n")
	if len(in.Snips) == 0 {
		b.WriteString("无片段。\n")
	}
	for _, snip := range in.Snips {
		fmt.Fprintf(&b, "**%s**", weeklyMarkdownText(strings.Join(strings.Fields(snip.SourceTitle), " ")))
		if snip.CitationURL != "" {
			fmt.Fprintf(&b, " · %s", weeklyMarkdownLink("回听与核对原文", weeklyURL(in.PublicURL, snip.CitationURL)))
		}
		b.WriteString("\n\n")
		if text := strings.TrimSpace(snip.Text); text != "" {
			for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
				fmt.Fprintf(&b, "> %s\n", weeklyMarkdownText(line))
			}
		} else {
			b.WriteString("快照原文不可用。\n")
		}
		b.WriteByte('\n')
	}
	b.WriteString("\n## 个人理解与反思\n\n以下为个人记录（非原文）。\n\n")
	personalCount := 0
	for _, snip := range in.Snips {
		if note := strings.TrimSpace(snip.Note); note != "" {
			fmt.Fprintf(&b, "**片段备注（非原文）** · %s\n\n%s\n\n",
				weeklyMarkdownText(strings.Join(strings.Fields(snip.SourceTitle), " ")), weeklyMarkdownText(note))
			personalCount++
		}
	}
	for _, note := range in.Notes {
		if text := strings.TrimSpace(note.Text); text != "" {
			fmt.Fprintf(&b, "**个人笔记（非原文）** · %s\n\n%s\n\n",
				weeklyMarkdownLink("查看笔记", weeklyURL(in.PublicURL, note.URL)), weeklyMarkdownText(text))
			personalCount++
		}
	}
	if personalCount == 0 {
		b.WriteString("无个人记录。\n")
	}
	b.WriteString("\n## 通过审校的知识文章\n\n")
	if len(in.Articles) == 0 {
		b.WriteString("无文章。\n")
	}
	for _, article := range in.Articles {
		fmt.Fprintf(&b, "- %s\n", weeklyMarkdownLink(strings.Join(strings.Fields(article.Title), " "), weeklyURL(in.PublicURL, article.URL)))
	}
	return b.String()
}

var weeklyMarkdownEscaper = strings.NewReplacer(`\`, `\\`, "<", "&lt;", ">", "&gt;", "&", "&amp;", "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`, "#", `\#`, "-", `\-`, "+", `\+`, "!", `\!`, "=", `\=`, ".", `\.`)

func weeklyMarkdownText(text string) string {
	return weeklyMarkdownEscaper.Replace(text)
}

func weeklyMarkdownLink(text, link string) string {
	if link == "" {
		return weeklyMarkdownText(text)
	}
	link = strings.NewReplacer("<", "%3C", ">", "%3E", " ", "%20", "\r", "%0D", "\n", "%0A").Replace(link)
	return fmt.Sprintf("[%s](<%s>)", weeklyMarkdownText(text), link)
}

func weeklyURL(base, link string) string {
	if strings.HasPrefix(link, "/") {
		return strings.TrimRight(base, "/") + link
	}
	return link
}

// WeeklyDigestReadwiseHighlights converts quotes and owner notes to Readwise
// highlights. Notes retain their personal label and article links stay in Markdown.
func WeeklyDigestReadwiseHighlights(in WeeklyDigestInput) []ReadwiseHighlight {
	var out []ReadwiseHighlight
	for _, snip := range in.Snips {
		if text := strings.TrimSpace(snip.Text); text != "" {
			note := "随听片段（原文引用）"
			if personal := strings.TrimSpace(snip.Note); personal != "" {
				note += " · 个人备注（非原文）：" + personal
			}
			out = append(out, ReadwiseHighlight{Text: truncate(text), Title: snip.SourceTitle, Note: note,
				SourceURL: weeklyURL(in.PublicURL, snip.CitationURL), SourceType: "orangecast", Category: "podcasts",
				Location: int(snip.StartSeconds), LocationType: "time_offset"})
		}
	}
	for _, note := range in.Notes {
		if text := strings.TrimSpace(note.Text); text != "" {
			out = append(out, ReadwiseHighlight{Text: truncate(text), Title: "每周学习摘要", Note: "个人笔记（非原文）",
				SourceURL: weeklyURL(in.PublicURL, note.URL), SourceType: "orangecast", Category: "articles"})
		}
	}
	return out
}

// WriteWeeklyDigestToObsidian writes content atomically inside the vault and
// returns the destination path. filename must be a single file name.
func WriteWeeklyDigestToObsidian(vaultDir, filename, content string) (string, error) {
	if strings.TrimSpace(vaultDir) == "" {
		return "", errors.New("未配置 OBSIDIAN_EXPORT_DIR")
	}
	if strings.TrimSpace(filename) == "" || filename == "." || strings.Contains(filename, "..") || strings.ContainsAny(filename, "/\\:\x00") {
		return "", errors.New("无效的周报文件名")
	}
	if err := os.MkdirAll(vaultDir, 0o755); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(vaultDir, ".weekly-digest-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(content)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return "", err
	}
	path := filepath.Join(vaultDir, filename)
	if err := os.Rename(file.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}
