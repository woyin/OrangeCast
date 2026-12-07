package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/woyin/orangecast/internal/models"
)

// TestDOMHookBrowser 在 Chromium 中运行真实页面与脚本。设 CWP_DOM_BROWSER=1
// 启用，需在 PATH 中提供 agent-browser。播放器使用临时库里的本地 WAV。
func TestDOMHookBrowser(t *testing.T) {
	if os.Getenv("CWP_DOM_BROWSER") != "1" {
		t.Skip("设置 CWP_DOM_BROWSER=1 启用浏览器回归")
	}
	browser, err := exec.LookPath("agent-browser")
	if err != nil {
		t.Fatalf("浏览器回归需要 agent-browser: %v", err)
	}
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "dom-browser@example.test", "dom-browser-fixture")
	sourceID := domSeedEpisode(t, srv, "dom-browser", "浏览器回归单集", "", nil)
	seedTranscript(t, srv, sourceID)
	const audioName = "dom-browser.wav"
	audioPath := filepath.Join(srv.cfg.EvidenceDir, audioName)
	if err := writeBrowserAcceptanceWAV(audioPath, 60); err != nil {
		t.Fatal(err)
	}
	audio, err := os.ReadFile(audioPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.UpsertEvidenceAudio(t.Context(), models.SourceEpisode, sourceID, audioName, "wav", int64(len(audio)), fmt.Sprintf("%x", sha256.Sum256(audio))); err != nil {
		t.Fatal(err)
	}

	snapshot, err := srv.store.FreezeSourceSnapshot(t.Context(), models.SourceEpisode, sourceID)
	if err != nil {
		t.Fatal(err)
	}
	excerpt, err := srv.store.CreateLearningExcerpt(t.Context(), snapshot.ID, []string{"seg-0001"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.UpdateLearningExcerptMeta(t.Context(), excerpt.ID, "复盘测试", []string{"测试标签"}); err != nil {
		t.Fatal(err)
	}

	httpServer := httptest.NewServer(srv.Router())
	t.Cleanup(httpServer.Close)
	session := fmt.Sprintf("cwp-dom-%x", time.Now().UnixNano())
	command := func(ctx context.Context, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, browser, append([]string{"--session", session, "--json"}, args...)...)
		cmd.WaitDelay = time.Second
		cmd.Env = append(os.Environ(), "AGENT_BROWSER_DEFAULT_TIMEOUT=5000")
		return cmd.CombinedOutput()
	}
	t.Cleanup(func() {
		if output, err := command(context.Background(), "close"); err != nil {
			t.Errorf("关闭测试浏览器: %v\n%s", err, output)
		}
	})
	run := func(t *testing.T, step string, args ...string) []byte {
		t.Helper()
		result, err := command(t.Context(), args...)
		if err != nil {
			t.Fatalf("%s: %v\n%s", step, err, result)
		}
		return result
	}
	eval := func(t *testing.T, step, script string) string {
		t.Helper()
		output := run(t, step, "eval", script)
		var response struct {
			Success bool
			Data    struct{ Result json.RawMessage }
		}
		if err := json.Unmarshal(output, &response); err != nil || !response.Success {
			t.Fatalf("%s: 浏览器执行失败: %s", step, output)
		}
		return string(response.Data.Result)
	}
	wait := func(t *testing.T, step, condition string) {
		t.Helper()
		const script = `new Promise(resolve => {
			const until = performance.now() + 4000;
			function check() {
				if (%s) resolve(true);
				else if (performance.now() >= until) resolve(false);
				else requestAnimationFrame(check);
			}
			check();
		})`
		if got := eval(t, step, fmt.Sprintf(script, condition)); got != "true" {
			state := eval(t, step, `({page: location.pathname, focus: document.activeElement?.id, drawer: document.querySelector('.nav-toggle')?.getAttribute('aria-expanded'), paused: document.getElementById('audio-player')?.paused})`)
			t.Fatalf("%s: 等待条件超时，页面状态 %s", step, state)
		}
	}

	run(t, "打开测试浏览器", "open", "about:blank")
	run(t, "设置窄屏视口", "set", "viewport", "375", "812")
	run(t, "设置临时测试会话", "cookies", "set", cookie.Name, cookie.Value, "--url", httpServer.URL, "--httpOnly")
	run(t, "冷启动首页", "open", httpServer.URL+"/dashboard")
	wait(t, "首页脚本就绪", `!!window.CWPNavigation && !!window.CWPVoice && !!document.querySelector('.learning-home-form')`)
	const assetMetrics = `(() => {
		const scripts = performance.getEntriesByType('resource').filter(entry => new URL(entry.name).pathname.endsWith('.js'));
		return {count: scripts.length, bytes: scripts.reduce((total, entry) => total + entry.decodedBodySize, 0)};
	})()`
	var assets struct{ Count, Bytes int }
	if raw := eval(t, "测量首页脚本", assetMetrics); json.Unmarshal([]byte(raw), &assets) != nil || assets.Count == 0 || assets.Count > 24 {
		t.Fatalf("首页脚本超出预期：%s", raw)
	}
	t.Logf("冷启动首页脚本 %d 个、%d 字节", assets.Count, assets.Bytes)
	const playerLoads = `performance.getEntriesByName(new URL('/static/player.js', location.origin).href).length`
	if got := eval(t, "首页尚未下载来源播放器模块", playerLoads); got != "0" {
		t.Fatalf("首页请求了页面专用播放器脚本：%s", got)
	}
	if got := eval(t, "站内打开真实节目详情", fmt.Sprintf(`CWPNavigation.visit(%q)`, "/sources/episode/"+sourceID)); got != "true" {
		t.Fatalf("站内加载节目详情失败：%s", got)
	}
	wait(t, "仅进入来源页时加载来源模块", playerLoads+` === 1 && !!document.querySelector('#play-btn')`)

	t.Run("离线更新回退", func(t *testing.T) {
		// 向真实页面的 service worker 消息监听器发送本地投票请求。
		const script = `(() => {
			const panel = document.getElementById('voice-recorder');
			const {hidden} = panel, voice = window.CWPVoice;
			function vote(value) {
				panel.hidden = value;
				let reply;
				const event = new Event('message');
				Object.defineProperties(event, {
					data: {value: {type: 'OFFLINE_UPDATE_CHECK', proposal: 'fixture'}},
					source: {value: {postMessage(message) { reply = message; }}}
				});
				navigator.serviceWorker.dispatchEvent(event);
				return reply?.type === 'OFFLINE_UPDATE_VOTE' && reply.proposal === 'fixture' ? reply.safe : null;
			}
			try {
				window.CWPVoice = undefined;
				return [vote(true), vote(false)];
			} finally {
				window.CWPVoice = voice;
				panel.hidden = hidden;
			}
		})()`
		if got := eval(t, "录音状态接口不可用时的升级投票", script); got != "[true,false]" {
			t.Errorf("升级投票（面板隐藏、面板可见）=%s，期望 [true,false]", got)
		}
	})

	t.Run("证据按需加载与键盘跳播", func(t *testing.T) {
		if got := eval(t, "初次渲染没有重复证据选项", `document.querySelectorAll('[data-candidate-citation]').length`); got != "0" {
			t.Fatalf("首屏证据选项数 %s，期望 0", got)
		}
		const advanced = `document.getElementById('material-candidate-form').closest('details')`
		eval(t, "聚焦高级操作", advanced+`.querySelector('summary').focus()`)
		run(t, "通过键盘展开高级操作", "press", "Enter")
		wait(t, "高级操作已展开", advanced+`.open`)
		run(t, "聚焦证据选择器", "focus", "[data-candidate-segments] summary")
		run(t, "通过键盘展开证据选择器", "press", "Enter")
		wait(t, "证据选择器已展开", `document.querySelector('[data-candidate-segments]').open`)
		wait(t, "按需显示两条证据", `document.querySelectorAll('[data-candidate-citation]').length === 2`)
		run(t, "选择第二句证据", "check", `[data-candidate-citation][value="seg-0002"]`)
		wait(t, "表单保留第二句证据身份", `JSON.parse(document.getElementById('candidate-citations-json').value)[0] === 'seg-0002'`)
		eval(t, "聚焦第二句跳播按钮", `document.querySelectorAll('.seg-seek')[1].focus()`)
		run(t, "按 Enter 跳播", "press", "Enter")
		wait(t, "跳到第二句并播放", `document.getElementById('audio-player')?.currentTime >= 5 && !document.getElementById('audio-player').paused`)
		run(t, "暂停以验证下一条旅程", "click", "#play-btn")
	})

	t.Run("窄屏导航与连续收听", func(t *testing.T) {
		const drawer = `document.querySelector('.nav-toggle')?.getAttribute('aria-expanded')`
		run(t, "打开导航抽屉", "click", ".nav-toggle")
		wait(t, "导航抽屉展开", drawer+` === 'true' && document.body.classList.contains('nav-open')`)
		run(t, "按 Escape 关闭抽屉", "press", "Escape")
		wait(t, "导航抽屉关闭", drawer+` === 'false' && !document.body.classList.contains('nav-open')`)

		run(t, "播放本地节目", "click", "#play-btn")
		wait(t, "原音实际播放", `document.getElementById('audio-player')?.currentTime > 0 && !document.getElementById('audio-player').paused`)
		eval(t, "记录当前画面与音频", `({id: (window.domTestAudio = document.getElementById('audio-player')).id, view: (window.domTestView = document.getElementById('page-view')).id, position: (window.domTestPosition = window.domTestAudio.currentTime)})`)
		run(t, "重新打开导航", "click", ".nav-toggle")
		run(t, "访问笔记", "click", `.nav-quick-link[href="/notes"]`)
		wait(t, "换页、恢复焦点且同一播放器继续", `location.pathname === '/notes' && document.activeElement?.id === 'page-view' && document.activeElement !== window.domTestView && window.domTestAudio === document.getElementById('audio-player') && !window.domTestAudio.paused && window.domTestAudio.currentTime > window.domTestPosition`)
		run(t, "打开片段导航", "click", ".nav-toggle")
		run(t, "访问随听片段", "click", `.nav-quick-link[href="/snips"]`)
		wait(t, "片段页继续播放", `location.pathname === '/snips' && document.querySelector('article.snip') && window.domTestAudio === document.getElementById('audio-player') && !window.domTestAudio.paused`)
		run(t, "选择片段标签", "click", ".tags a[href^='/snips?tag=']")
		wait(t, "标签页继续播放", `new URLSearchParams(location.search).get('tag') === '测试标签' && !window.domTestAudio.paused`)
		run(t, "输入备注关键词", "fill", ".snip-filter input[name=q]", "复盘")
		run(t, "提交片段筛选", "click", ".snip-filter button")
		wait(t, "组合筛选且同一播放器继续", `new URLSearchParams(location.search).get('q') === '复盘' && document.querySelector('article.snip') && window.domTestAudio === document.getElementById('audio-player') && !window.domTestAudio.paused`)
	})

	t.Run("进度轮询保留任务焦点", func(t *testing.T) {
		eval(t, "打开任务进度", `CWPNavigation.visit('/progress')`)
		wait(t, "队列任务可见", `!!document.querySelector('#queued-list [data-progress-job] a')`)
		eval(t, "聚焦队列链接", `(window.domTestJobLink = document.querySelector('#queued-list [data-progress-job] a')).focus()`)
		progress, err := srv.store.GetProcessingProgress(t.Context())
		if err != nil || len(progress.Queued) != 1 {
			t.Fatalf("进度夹具应有一个排队任务：%+v %v", progress, err)
		}
		if ok, err := srv.store.MarkJobRunning(t.Context(), progress.Queued[0].ID); err != nil || !ok {
			t.Fatalf("设置任务运行状态：%t %v", ok, err)
		}
		if got := eval(t, "轮询后焦点移到同一任务的新位置", `new Promise(resolve => {
			const until = performance.now() + 7000;
			function check() {
				const link = document.querySelector('.status-bar.processing a');
				if (link || performance.now() >= until) resolve(!!link && document.activeElement === link && link.href === window.domTestJobLink.href);
				else requestAnimationFrame(check);
			}
			check();
		})`); got != "true" {
			t.Errorf("任务跨状态后仍应保持该任务的键盘焦点，实际 %s", got)
		}
	})
}
