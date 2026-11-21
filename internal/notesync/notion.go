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
	"strings"
	"time"
)

const (
	notionPagesEndpoint  = "https://api.notion.com/v1/pages"
	notionBlocksEndpoint = "https://api.notion.com/v1/blocks/"
	notionAPIVersion     = "2022-06-28"
	notionTextMaxRunes   = 1900 // 单个 rich_text 上限 2000，留出余量
	notionTextsPerBlock  = 100  // 单个块最多 100 个 rich_text
	notionChildrenPerReq = 100  // 创建页面/追加 children 时每批上限
)

// NotionPageInput 描述一次同步到 Notion 数据库的来源完整摘要与个人输入。
type NotionPageInput struct {
	Title     string
	SourceURL string
	Summary   string
	Quotes    []string
	KeyPoints []string
	Snips     []string
	Questions []string // 练习问题（问题原文；提示由调用方标注为 AI）
	Notes     []string // 两类 Owner 笔记（每行带身份前缀：来源笔记 / 我的理解（非原文））
}

// NotionPushResult 是一次推送的真实结果：页面身份与已写入块数。
// 长内容分批追加时，即使后续批次失败，调用方也能据此显示已创建页面与已写入比例。
type NotionPushResult struct {
	PageID  string
	PageURL string
	Blocks  int // 已成功写入的块数
	Planned int // 计划写入的块数
}

// Notion 通过官方 Notion API 创建页面。每次同步都会新建一页，不自动更新已有页面。
type Notion struct {
	Token      string
	DatabaseID string
	Endpoint   string       // 空则使用官方地址（测试可替换为 .../v1/pages）
	Client     *http.Client // 空则使用 30s 默认客户端
}

// PushPage 在目标数据库下新建一页，返回新建页面的身份与块数。
// 超出 Notion 单次 children 上限的内容按 100 块分批追加（PATCH /v1/blocks/{id}/children），
// 不截断、不丢弃后面的个人内容；单条长文本按 1900 字符切分为多个 rich_text。
func (n *Notion) PushPage(ctx context.Context, in NotionPageInput) (NotionPushResult, error) {
	res := NotionPushResult{}
	if strings.TrimSpace(n.Token) == "" || strings.TrimSpace(n.DatabaseID) == "" {
		return res, errors.New("未配置 NOTION_TOKEN 或 NOTION_DATABASE_ID")
	}
	endpoint := n.Endpoint
	if endpoint == "" {
		endpoint = notionPagesEndpoint
	}
	client := n.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = "OrangeCast 笔记"
	}
	children := notionChildren(in)
	res.Planned = len(children)

	payload := map[string]any{
		"parent": map[string]any{"database_id": strings.TrimSpace(n.DatabaseID)},
		"properties": map[string]any{
			"title": map[string]any{"title": notionRich(splitRunes(title, notionTextMaxRunes))},
		},
	}
	first := children
	if len(first) > notionChildrenPerReq {
		first = first[:notionChildrenPerReq]
	}
	if len(first) > 0 {
		payload["children"] = first
	}
	status, body, err := n.doJSON(ctx, client, http.MethodPost, endpoint, payload)
	if err != nil {
		return res, fmt.Errorf("请求 Notion 失败：%w", err)
	}
	if status < 200 || status > 299 {
		return res, fmt.Errorf("Notion 返回 HTTP %d：%s", status, strings.TrimSpace(string(body)))
	}
	var created struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &created); err != nil || (created.ID == "" && created.URL == "") {
		return res, errors.New("Notion 返回的页面身份无法解析")
	}
	res.PageID, res.PageURL = created.ID, created.URL
	if res.PageURL == "" {
		res.PageURL = res.PageID
	}
	res.Blocks = len(first)
	for start := notionChildrenPerReq; start < len(children); start += notionChildrenPerReq {
		end := min(start+notionChildrenPerReq, len(children))
		if err := n.appendChildren(ctx, client, res.PageID, children[start:end]); err != nil {
			return res, fmt.Errorf("页面已新建（不自动更新已有页面）：%s；仅写入 %d/%d 块，后续追加失败：%w", res.PageURL, res.Blocks, res.Planned, err)
		}
		res.Blocks = end
	}
	return res, nil
}

// appendChildren 追加一批子块（每批最多 100）。失败时返回具体原因，由调用方保留已写入进度。
func (n *Notion) appendChildren(ctx context.Context, client *http.Client, pageID string, blocks []map[string]any) error {
	if strings.TrimSpace(pageID) == "" {
		return errors.New("缺少页面 ID，无法追加内容")
	}
	status, body, err := n.doJSON(ctx, client, http.MethodPatch, n.childrenEndpoint(pageID), map[string]any{"children": blocks})
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return fmt.Errorf("Notion 追加块返回 HTTP %d：%s", status, strings.TrimSpace(string(body)))
	}
	return nil
}

// childrenEndpoint 由可注入的页面地址推出追加地址，测试与生产共用同一套推导。
func (n *Notion) childrenEndpoint(pageID string) string {
	base := strings.TrimSuffix(n.Endpoint, "/")
	if base != "" {
		if i := strings.LastIndex(base, "/pages"); i >= 0 {
			return base[:i] + "/blocks/" + url.PathEscape(pageID) + "/children"
		}
	}
	return notionBlocksEndpoint + url.PathEscape(pageID) + "/children"
}

func (n *Notion) doJSON(ctx context.Context, client *http.Client, method, endpoint string, payload any) (int, []byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(n.Token))
	req.Header.Set("Notion-Version", notionAPIVersion)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	return resp.StatusCode, body, nil
}

// notionChildren 按固定顺序组装全部块：来源回链、摘要、要点、金句、Snip、练习问题、Owner 笔记。
// 分类标签写进标题，避免把 AI 归纳或个人文本当成逐字原文。
func notionChildren(in NotionPageInput) []map[string]any {
	var out []map[string]any
	if u := strings.TrimSpace(in.SourceURL); u != "" {
		out = append(out, notionTextBlocks("原文回链："+u, false)...)
	}
	if s := strings.TrimSpace(in.Summary); s != "" {
		out = append(out, notionHeading("摘要（AI 归纳·非原文）"))
		out = append(out, notionTextBlocks(s, false)...)
	}
	section := func(heading string, items []string) {
		var valid []string
		for _, item := range items {
			if t := strings.TrimSpace(item); t != "" {
				valid = append(valid, t)
			}
		}
		if len(valid) == 0 {
			return
		}
		out = append(out, notionHeading(heading))
		for _, item := range valid {
			out = append(out, notionTextBlocks(item, true)...)
		}
	}
	section("关键要点（AI 归纳·非原文）", in.KeyPoints)
	section("金句（逐字原文）", in.Quotes)
	section("随听片段（Snip·逐字原文）", in.Snips)
	section("练习问题（问题原文；提示为 AI）", in.Questions)
	section("Owner 个人笔记（按行首身份前缀区分）", in.Notes)
	return out
}

// notionTextBlocks 把一条文本转成同一类型的块：超长文本先切成多个 rich_text，
// 超过单块 rich_text 上限时继续用同类型块承接，确保不静默丢弃尾部内容。
func notionTextBlocks(text string, bullet bool) []map[string]any {
	parts := splitRunes(text, notionTextMaxRunes)
	kind := "paragraph"
	if bullet {
		kind = "bulleted_list_item"
	}
	var out []map[string]any
	for start := 0; start < len(parts); start += notionTextsPerBlock {
		end := min(start+notionTextsPerBlock, len(parts))
		out = append(out, notionBlock(kind, notionRich(parts[start:end])))
	}
	return out
}

func notionHeading(text string) map[string]any {
	return notionBlock("heading_2", notionRich(splitRunes(strings.TrimSpace(text), notionTextMaxRunes)))
}

func notionBlock(kind string, rich []map[string]any) map[string]any {
	return map[string]any{
		"object": "block",
		"type":   kind,
		kind:     map[string]any{"rich_text": rich},
	}
}

func notionRich(parts []string) []map[string]any {
	rich := make([]map[string]any, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		rich = append(rich, map[string]any{"type": "text", "text": map[string]any{"content": p}})
	}
	if len(rich) == 0 {
		rich = append(rich, map[string]any{"type": "text", "text": map[string]any{"content": ""}})
	}
	return rich
}

// splitRunes 按 rune 数量切分，避免把多字节字符截断成半个。
func splitRunes(s string, size int) []string {
	if size <= 0 {
		return []string{s}
	}
	r := []rune(strings.TrimSpace(s))
	if len(r) == 0 {
		return nil
	}
	var out []string
	for start := 0; start < len(r); start += size {
		end := min(start+size, len(r))
		out = append(out, string(r[start:end]))
	}
	return out
}
