// Package notesync 把知识卡片同步到外部笔记工具：Readwise（API）与 Obsidian（写入本地 vault 目录）。
package notesync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/woyin/orangecast/internal/provider"
)

const (
	readwiseEndpoint = "https://readwise.io/api/v2/highlights/"
	batchSize        = 100
	maxTextRunes     = 8000 // Readwise 单条上限 8191
)

// Highlight 是一条要推送到 Readwise 的高光。
type Highlight struct {
	Text         string `json:"text"`
	Title        string `json:"title"`
	Author       string `json:"author,omitempty"`
	SourceURL    string `json:"source_url,omitempty"`
	SourceType   string `json:"source_type"`
	Category     string `json:"category"`
	Note         string `json:"note,omitempty"`
	Location     int    `json:"location,omitempty"`
	LocationType string `json:"location_type,omitempty"`
}

// Highlights 把知识卡片转成 Readwise 高光。
// 金句是逐字原文，直接作为高光；关键要点是 AI 归纳，附上“AI 要点”备注，避免被当成原文。
// 每条高光的位置与链接都由 Citation 经程序解析得到，解析不出时间的条目仍保留但不带位置。
func Highlights(card *provider.KnowledgeCard, segments []provider.Segment, title, author, baseURL, sourceType, sourceID string) []Highlight {
	var out []Highlight
	link := func(citations []string) (string, int, bool) {
		for _, c := range citations {
			if start, _, ok := provider.ResolveCitationRange(c, segments); ok {
				u := fmt.Sprintf("%s/sources/%s/%s?t=%s#seg-%s", strings.TrimSuffix(baseURL, "/"), sourceType, sourceID, strconv.FormatFloat(start, 'f', 1, 64), c)
				return u, int(start), true
			}
		}
		return fmt.Sprintf("%s/sources/%s/%s", strings.TrimSuffix(baseURL, "/"), sourceType, sourceID), 0, false
	}
	add := func(text, note string, citations []string) {
		text = truncate(strings.TrimSpace(text))
		if text == "" {
			return
		}
		u, loc, ok := link(citations)
		h := Highlight{Text: text, Title: title, Author: author, SourceURL: u, SourceType: "orangecast", Category: "podcasts", Note: note}
		if ok {
			h.Location, h.LocationType = loc, "time_offset"
		}
		out = append(out, h)
	}
	for _, q := range card.Quotes {
		add(q.Text, "", q.Citations)
	}
	for _, k := range card.KeyPoints {
		text := k.Content
		if k.Description != "" {
			text += "：" + k.Description
		}
		add(text, "AI 要点（非原文）", k.Citations)
	}
	return out
}

// PersonalHighlight 表示用户在收听时亲手保存的片段（Snip）或个人笔记。
type PersonalHighlight struct {
	Kind string // "snip" | "source_note" | "owner_reflection"
	Text string
	Note string
	// Evidence 是证据身份（例如“转录快照 v1（历史；当前 v2）”）。它写入备注，
	// 让外部工具里的条目仍能说明自己来自哪个版本，而不是只靠当前版本猜。
	Evidence string
	// Citations 解析来源页的 ?t= / ?ref= 跳转。
	Citations []string
	// SnapshotID 与 StartSeconds 存在时，Snip/来源笔记直接链接冻结快照的证据页，
	// 保证历史版本可回跳（不因转录更新而指向另一段文字）。
	SnapshotID   string
	StartSeconds float64
}

// HighlightsWithPersonal 在知识卡片金句与要点之外，一并附带用户保存的 Snip 与个人笔记。
// 严格保留身份备注（Snip 原文片段 / 来源笔记 / 个人理解非原文），避免混淆原文与个人推论。
func HighlightsWithPersonal(card *provider.KnowledgeCard, segments []provider.Segment, title, author, baseURL, sourceType, sourceID string, personal []PersonalHighlight) []Highlight {
	out := Highlights(card, segments, title, author, baseURL, sourceType, sourceID)
	base := strings.TrimSuffix(baseURL, "/")
	for _, p := range personal {
		text := truncate(strings.TrimSpace(p.Text))
		if text == "" {
			continue
		}
		sourceURL := fmt.Sprintf("%s/sources/%s/%s", base, sourceType, sourceID)
		loc, hasLoc := 0, false
		if p.SnapshotID != "" && p.Kind != "owner_reflection" {
			sourceURL = fmt.Sprintf("%s/evidence/%s?t=%s", base, url.PathEscape(p.SnapshotID), strconv.FormatFloat(p.StartSeconds, 'f', 1, 64))
			loc, hasLoc = int(p.StartSeconds), true
		} else {
			for _, c := range p.Citations {
				if start, _, ok := provider.ResolveCitationRange(c, segments); ok {
					queryKey := "t"
					if p.Kind == "owner_reflection" {
						queryKey = "ref"
					}
					sourceURL = fmt.Sprintf("%s/sources/%s/%s?%s=%s#seg-%s", base, sourceType, sourceID, queryKey, strconv.FormatFloat(start, 'f', 1, 64), c)
					loc, hasLoc = int(start), true
					break
				}
			}
		}
		noteLabel := "Snip 原文片段"
		switch p.Kind {
		case "owner_reflection":
			noteLabel = "个人理解笔记（非原文）"
		case "source_note":
			noteLabel = "来源笔记"
		}
		if e := strings.TrimSpace(p.Evidence); e != "" {
			noteLabel += " · " + e
		}
		if strings.TrimSpace(p.Note) != "" {
			noteLabel += "：" + strings.TrimSpace(p.Note)
		}
		h := Highlight{Text: text, Title: title, Author: author, SourceURL: sourceURL, SourceType: "orangecast", Category: "podcasts", Note: noteLabel}
		if hasLoc {
			h.Location, h.LocationType = loc, "time_offset"
		}
		out = append(out, h)
	}
	return out
}

func truncate(s string) string {
	if utf8.RuneCountInString(s) <= maxTextRunes {
		return s
	}
	return string([]rune(s)[:maxTextRunes])
}

// Readwise 通过 Readwise API v2 推送高光。
type Readwise struct {
	Token      string
	Endpoint   string        // 空则用官方地址（测试可替换）
	Client     *http.Client  // 空则用 30 秒超时的默认客户端
	MaxRetries int           // 429/5xx 的重试次数上限（默认 2，即最多 3 次尝试）
	RetryBase  time.Duration // 重试基础间隔（默认 500ms；测试可缩短）
}

// PushResult 是一次推送的可呈现结果：已提交条数、总批数与实际重试次数。
// 调用方据此明确说明“部分成功”与“重试过几次”，而不是只报一个错误。
type PushResult struct {
	Sent    int
	Batches int
	Retries int
}

// Push 分批推送，返回已提交的条数与重试次数。Readwise 按标题+作者+文本去重，重复推送是安全的。
// 429/5xx 与网络错误按 Retry-After（有则用，最多 5 秒）或指数退避重试；失败时仍返回已提交条数。
func (r *Readwise) Push(ctx context.Context, hs []Highlight) (PushResult, error) {
	var res PushResult
	if strings.TrimSpace(r.Token) == "" {
		return res, errors.New("未配置 READWISE_TOKEN")
	}
	endpoint, client := r.Endpoint, r.Client
	if endpoint == "" {
		endpoint = readwiseEndpoint
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	maxRetries, base := r.MaxRetries, r.RetryBase
	if maxRetries < 0 {
		maxRetries = 0
	}
	if base <= 0 {
		base = 500 * time.Millisecond
	}
	res.Batches = (len(hs) + batchSize - 1) / batchSize
	for start := 0; start < len(hs); start += batchSize {
		end := min(start+batchSize, len(hs))
		body, _ := json.Marshal(map[string]any{"highlights": hs[start:end]})
		attempt := 0
		for {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
			if err != nil {
				return res, err
			}
			req.Header.Set("Authorization", "Token "+r.Token)
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				if attempt < maxRetries && ctx.Err() == nil {
					if !sleep(ctx, retryDelay(nil, attempt, base)) {
						return res, ctx.Err()
					}
					attempt++
					res.Retries++
					continue
				}
				return res, fmt.Errorf("Readwise 第 %d/%d 批请求失败（已提交 %d/%d 条，重试 %d 次）：%w", start/batchSize+1, res.Batches, res.Sent, len(hs), res.Retries, err)
			}
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
				res.Sent += end - start
				break
			}
			if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) && attempt < maxRetries && ctx.Err() == nil {
				if !sleep(ctx, retryDelay(resp, attempt, base)) {
					return res, ctx.Err()
				}
				attempt++
				res.Retries++
				continue
			}
			return res, fmt.Errorf("Readwise 第 %d/%d 批失败（已提交 %d/%d 条，已重试 %d 次）：HTTP %d：%s", start/batchSize+1, res.Batches, res.Sent, len(hs), res.Retries, resp.StatusCode, strings.TrimSpace(string(msg)))
		}
	}
	return res, nil
}

// retryDelay 优先使用 Retry-After（秒），否则按基础间隔指数退避；两者都封顶 5 秒。
func retryDelay(resp *http.Response, attempt int, base time.Duration) time.Duration {
	const cap = 5 * time.Second
	if resp != nil {
		if v := strings.TrimSpace(resp.Header.Get("Retry-After")); v != "" {
			if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
				d := time.Duration(secs) * time.Second
				if d < base {
					d = base
				}
				if d > cap {
					d = cap
				}
				return d
			}
		}
	}
	d := base << attempt
	if d <= 0 || d > cap {
		return cap
	}
	return d
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// WriteObsidianSource 把 Markdown 写入 vault 目录，返回最终路径。
// 文件名会清理路径分隔符等字符，写入位置始终在 dir 之内。
// 同名文件只有在确实属于本来源（frontmatter 的 source_type/source_id 一致）时才更新；
// 其它来源或用户自己的同名笔记一律不覆盖，改用带来源 ID 的独立文件名。
func WriteObsidianSource(dir, sourceType, sourceID, title, markdown string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("未配置 OBSIDIAN_EXPORT_DIR")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	base := safeName(title)
	suffix := shortSourceID(sourceID)
	candidates := []string{base + ".md", base + "-" + suffix + ".md"}
	for i := 2; i <= 20; i++ {
		candidates = append(candidates, fmt.Sprintf("%s-%s-%d.md", base, suffix, i))
	}
	for _, name := range candidates {
		p := filepath.Join(dir, name)
		owned, err := obsidianFileOwnedBy(p, sourceType, sourceID)
		if err != nil {
			return "", err
		}
		if !owned {
			continue
		}
		if err := os.WriteFile(p, []byte(markdown), 0o644); err != nil {
			return "", err
		}
		return p, nil
	}
	return "", errors.New("同名文件过多，已拒绝覆盖任何非本来源文件")
}

// obsidianFileOwnedBy 判定目标路径是否可写：不存在（可新建）或已是本来源的导出。
// 读取失败时按“不可写”报错，避免误覆盖用户文件。
func obsidianFileOwnedBy(path, sourceType, sourceID string) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	head := make([]byte, 4096)
	n, _ := io.ReadFull(f, head)
	content := string(head[:n])
	if !strings.HasPrefix(content, "---\n") {
		return false, nil
	}
	return strings.Contains(content, "\nsource_type: "+sourceType+"\n") &&
		strings.Contains(content, "\nsource_id: "+sourceID+"\n"), nil
}

// shortSourceID 把来源 ID 压成稳定短后缀，用于同名但不同来源的文件名。
func shortSourceID(sourceID string) string {
	var b strings.Builder
	for _, r := range sourceID {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			b.WriteRune(r)
		}
		if b.Len() >= 8 {
			break
		}
	}
	if b.Len() == 0 {
		return "source"
	}
	return b.String()
}

// safeName 去掉文件系统与 Obsidian 链接中不安全的字符，并限制长度。
func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '#', '^', '[', ']', 0:
			b.WriteRune('-')
		default:
			if r >= ' ' {
				b.WriteRune(r)
			}
		}
	}
	out := strings.Trim(strings.TrimSpace(b.String()), ".")
	if r := []rune(out); len(r) > 120 {
		out = string(r[:120])
	}
	if out == "" {
		return "untitled"
	}
	return out
}
