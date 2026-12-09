package server

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

func TestSpeakerInsightsRoutes(t *testing.T) {
	srv := newTestServer(t)
	session := claimOwnerAndLogin(t, srv, "speakers@example.com", "speaker-test-password")
	if rec := doWithCookie(srv, nil, http.MethodGet, "/speakers"); rec.Code != http.StatusSeeOther {
		t.Fatal(rec.Code)
	}
	if rec := doWithCookie(srv, session, http.MethodGet, "/speakers/"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "还没有经过确认的说话人") {
		t.Fatal(rec.Code, rec.Body.String())
	}
	episode := seedEpisodeWithTranscript(t, srv, "speakers")
	ctx := t.Context()
	if _, err := srv.store.DB.ExecContext(ctx, `UPDATE artifact_versions SET payload=? WHERE source_id=? AND kind='transcript'`, `{"segments":[{"id":"a","start":8.5,"text":"已确认发言","speaker":"A"},{"id":"b","start":10,"text":"未确认发言","speaker":"B"}]}`, episode); err != nil {
		t.Fatal(err)
	}
	name := "王 / 李"
	if err := srv.store.UpsertSpeakerMapping(ctx, models.SourceEpisode, episode, 1, "A", name); err != nil {
		t.Fatal(err)
	}
	path := "/speakers/" + url.PathEscape(name)
	if rec := doWithCookie(srv, session, http.MethodGet, "/speakers"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), path) {
		t.Fatal(rec.Code, rec.Body.String())
	}
	rec := doWithCookie(srv, session, http.MethodGet, path)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "已确认发言") || !strings.Contains(body, "/sources/episode/"+episode+"?t=8.500") || strings.Contains(body, "未确认发言") {
		t.Fatal(rec.Code, body)
	}
	if rec := doWithCookie(srv, session, http.MethodGet, "/speakers/B"); rec.Code != http.StatusNotFound {
		t.Fatal(rec.Code)
	}
}

func TestQuestionCompareRoutePreservesDetailAndStudy(t *testing.T) {
	srv := newTestServer(t)
	session := claimOwnerAndLogin(t, srv, "compare@example.com", "comparison-test-password")
	episode, note := seedKnowledgeLearning(t, srv)
	ctx := t.Context()
	q, err := srv.store.CreateLearningQuestion(ctx, store.LearningQuestion{Body: "如何比较观点？"})
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range []provider.LearningQuestionLink{{Kind: "source", SourceType: "episode", SourceID: episode}, {Kind: "note", ObjectID: note}} {
		q, err = srv.store.ChangeLearningQuestion(ctx, q.ID, q.Revision, store.LearningQuestionChange{Action: "link", Link: link})
		if err != nil {
			t.Fatal(err)
		}
	}
	path := "/questions/" + q.ID
	for _, route := range []string{path, path + "/study", path + "/compare"} {
		if rec := doWithCookie(srv, session, http.MethodGet, route); rec.Code != http.StatusOK {
			t.Fatal(route, rec.Code, rec.Body.String())
		}
	}
	if rec := doWithCookie(srv, nil, http.MethodGet, path+"/compare"); rec.Code != http.StatusSeeOther {
		t.Fatal(rec.Code)
	}
	notePath := "/notes/" + note + "/history"
	if rec := doWithCookie(srv, session, http.MethodGet, notePath); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	rec := doWithCookie(srv, session, http.MethodGet, path+"/compare")
	for _, expected := range []string{"如何比较观点？", "共识", "分歧", "未分类", "我的判断变化", "我希望先理清来源", "/sources/episode/" + episode, notePath} {
		if !strings.Contains(rec.Body.String(), expected) {
			t.Fatalf("missing %q in %s", expected, rec.Body.String())
		}
	}
	if rec := doWithCookie(srv, session, http.MethodGet, "/questions/missing/compare"); rec.Code != http.StatusNotFound {
		t.Fatal(rec.Code)
	}
}
