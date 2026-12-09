package server

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/woyin/orangecast/internal/auth"
	"github.com/woyin/orangecast/internal/store"
)

type speakerListEntry struct {
	store.ConfirmedSpeaker
	Href string
}

func (srv *Server) handleSpeakers(w http.ResponseWriter, r *http.Request) {
	speakers, err := srv.store.ListConfirmedSpeakers(r.Context())
	if err != nil {
		http.Error(w, "读取说话人失败", http.StatusInternalServerError)
		return
	}
	entries := make([]speakerListEntry, 0, len(speakers))
	for _, speaker := range speakers {
		name := url.PathEscape(speaker.Name)
		if name == "." || name == ".." {
			name = "%2E" + name[1:]
		}
		entries = append(entries, speakerListEntry{speaker, "/speakers/" + name})
	}
	if err := srv.tmpl.Render(w, "speakers.html", map[string]any{"Speakers": entries, "CSRF": auth.CSRFValue(r)}); err != nil {
		http.Error(w, "渲染说话人失败", http.StatusInternalServerError)
	}
}

func (srv *Server) handleSpeakerTimeline(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	segments, err := srv.store.SpeakerTimeline(r.Context(), name)
	if err != nil {
		http.Error(w, "读取发言时间线失败", http.StatusInternalServerError)
		return
	}
	if len(segments) == 0 {
		http.NotFound(w, r)
		return
	}
	if err := srv.tmpl.Render(w, "speakers.html", map[string]any{"Name": name, "Segments": segments, "CSRF": auth.CSRFValue(r)}); err != nil {
		http.Error(w, "渲染发言时间线失败", http.StatusInternalServerError)
	}
}

func (srv *Server) handleQuestionCompare(w http.ResponseWriter, r *http.Request) {
	comparison, err := srv.store.QuestionClaimComparison(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "读取问题观点对照失败", http.StatusInternalServerError)
		return
	}
	if err := srv.tmpl.Render(w, "question_compare.html", map[string]any{"Comparison": comparison, "CSRF": auth.CSRFValue(r)}); err != nil {
		http.Error(w, "渲染问题观点对照失败", http.StatusInternalServerError)
	}
}
