package server

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestCommuteNav(t *testing.T) {
	const route = "/dashboard"
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "commute-nav@example.com", "commute-test-password")
	doc := domRender(t, srv, cookie, route)

	nav := domSingle(t, doc, "site-nav", "static/nav-menu.js", route, "主导航")
	links := domFind(nav, func(node *html.Node) bool { return domHasClass(node, "nav-links") })
	if links == nil {
		t.Fatal("主导航缺少 .nav-links")
	}
	var groups []string
	for group := links.FirstChild; group != nil; group = group.NextSibling {
		if group.Data != "details" || !domHasClass(group, "nav-menu") {
			continue
		}
		summary := domFind(group, func(node *html.Node) bool { return node.Data == "summary" })
		if summary == nil || summary.FirstChild == nil {
			t.Fatal("导航分组缺少标题")
		}
		name := strings.TrimSpace(summary.FirstChild.Data)
		groups = append(groups, name)
		if name == "系统与治理" && domHasAttr(group, "open") {
			t.Error("系统与治理应默认折叠")
		}
	}
	want := []string{"现在就听", "今日消化", "深度思考与产出", "系统与治理"}
	if !slices.Equal(groups, want) {
		t.Errorf("顶层导航分组 = %q，期望 %q", groups, want)
	}

	shell := domSingle(t, doc, "listening-shell", "static/listening-session.js", route, "播放坞")
	queue := domFind(shell, func(node *html.Node) bool { return domHasClass(node, "dock-queue") })
	toggle := domSingle(t, doc, "listening-commute-toggle", "static/listening-session.js", route, "通勤模式开关")
	if queue == nil || !domHasAncestor(toggle, queue) || toggle.Data != "button" || domAttr(toggle, "aria-pressed") != "false" {
		t.Error("通勤模式开关应位于播放坞的 .dock-queue 中，且初始为未按下的按钮")
	}
}
