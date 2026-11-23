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
	run(t, "打开真实节目详情", "open", httpServer.URL+"/sources/episode/"+sourceID)
	wait(t, "页面脚本就绪", `!!window.CWPNavigation && !!window.CWPVoice && !!document.querySelector('#play-btn')`)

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
	})
}
