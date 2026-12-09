package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
)

func TestSpeakerTimelineUsesExactConfirmedSourceAndVersion(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	late := seedSnapshotEpisode(t, s)
	podcast, err := s.CreatePodcast(ctx, "https://feed.example.com/early.xml", "早期播客", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.MergeEpisodes(ctx, podcast.ID, []models.Episode{{GUID: "early", Title: "早期单集", AudioURL: "https://cdn.example.com/early.mp3"}}); err != nil {
		t.Fatal(err)
	}
	episodes, err := s.ListEpisodes(ctx, podcast.ID)
	if err != nil || len(episodes) != 1 {
		t.Fatal(episodes, err)
	}
	early := episodes[0].ID
	for _, fixture := range []struct{ id, date string }{{late, "2025-07-20"}, {early, "2025-07-01"}} {
		if _, err := s.DB.ExecContext(ctx, `UPDATE episodes SET published_at=? WHERE id=?`, fixture.date, fixture.id); err != nil {
			t.Fatal(err)
		}
		first := seedSnapshotTranscript(t, s, models.SourceEpisode, fixture.id, "first")
		next := seedSnapshotTranscript(t, s, models.SourceEpisode, fixture.id, "next")
		for _, version := range []int{first, next} {
			if _, err := s.DB.ExecContext(ctx, `UPDATE artifact_versions SET payload=? WHERE source_id=? AND version=?`, `{"segments":[{"id":"a","start":20,"text":"乙","speaker":" B "},{"id":"b","start":5,"text":"甲","speaker":"A"},{"id":"c","start":1,"text":"未确认","speaker":"C"}]}`, fixture.id, version); err != nil {
				t.Fatal(err)
			}
		}
		for _, label := range []string{"A", "B"} {
			if err := s.UpsertSpeakerMapping(ctx, models.SourceEpisode, fixture.id, first, label, "张三"); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.UpsertSpeakerMapping(ctx, models.SourceEpisode, fixture.id, next, "A", "李四"); err != nil {
			t.Fatal(err)
		}
	}
	speakers, err := s.ListConfirmedSpeakers(ctx)
	if err != nil || len(speakers) != 2 || speakers[0].Name != "张三" || speakers[0].SourceCount != 2 || speakers[0].UpdatedAt == "" {
		t.Fatalf("speakers = %+v, %v", speakers, err)
	}
	timeline, err := s.SpeakerTimeline(ctx, "张三")
	if err != nil || len(timeline) != 4 || timeline[0].SourceID != early || timeline[0].SegmentID != "b" || timeline[1].Text != "乙" || timeline[2].SourceID != late || timeline[3].TranscriptVersion != 1 {
		t.Fatalf("timeline = %+v, %v", timeline, err)
	}
	timeline, err = s.SpeakerTimeline(ctx, "C")
	if err != nil || len(timeline) != 0 {
		t.Fatalf("unconfirmed timeline = %+v, %v", timeline, err)
	}
}

func TestQuestionClaimComparisonUsesConfirmedLinksAndRecordedRoles(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	episode, snapshot := seedLearningExcerpt(t, s)
	q := createQuestion(t, s)
	var materials []provider.KnowledgeMaterial
	topic := provider.KnowledgeTopic{}
	addLink := func(kind, id, action string) {
		q = questionChange(t, s, q, LearningQuestionChange{Action: action, Link: provider.LearningQuestionLink{Kind: kind, ObjectID: id, SourceType: "episode", SourceID: episode}})
	}
	for _, role := range []string{"support", "complement", "opposition", "suggested", "reflection-first", "reflection-second"} {
		kind, action, citations := "source_note", "link", `["b"]`
		if role == "suggested" {
			action = "suggest"
		}
		if strings.HasPrefix(role, "reflection") {
			kind, citations = "owner_reflection", `[]`
		}
		note, err := s.CreateOwnerNote(ctx, models.OwnerNote{Kind: kind, SourceType: "episode", SourceID: episode, Content: role, CitationsJSON: citations})
		if err != nil {
			t.Fatal(err)
		}
		addLink("note", note.ID, action)
		switch role {
		case "reflection-first", "reflection-second":
			date := "2025-01-01"
			if role == "reflection-second" {
				date = "2025-02-01"
			}
			if _, err := s.DB.ExecContext(ctx, `UPDATE owner_notes SET created_at=? WHERE id=?`, date, note.ID); err != nil {
				t.Fatal(err)
			}
		case "support", "complement", "opposition":
			materials = append(materials, provider.KnowledgeMaterial{Kind: kind, ID: note.ID, Version: note.Revision})
			topic.Selection = append(topic.Selection, provider.KnowledgeSelection{MaterialID: note.ID, Role: role})
		}
	}
	addLink("source", "", "link")
	addLink("evidence", snapshot, "link")
	profile, err := s.EnsureDefaultEditorialProfile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reqJSON, err := json.Marshal(provider.KnowledgeArticleRequest{Question: &provider.FrozenLearningQuestion{ID: q.ID}, Materials: materials})
	if err != nil {
		t.Fatal(err)
	}
	topicJSON, err := json.Marshal(topic)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO knowledge_articles(id,profile_id,input_hash,input_json,topic_json,status,provider,model) VALUES ('comparison-article',?,'comparison',?,?,'passed','test','test')`, profile.ID, string(reqJSON), string(topicJSON)); err != nil {
		t.Fatal(err)
	}
	addLink("article", "comparison-article", "link")
	got, err := s.QuestionClaimComparison(ctx, q.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Question.ID != q.ID || len(got.Unclassified) != 2 || len(got.Support) != 1 || len(got.Complement) != 1 || len(got.Opposition) != 1 || len(got.OwnerNotes) != 2 {
		t.Fatalf("comparison = %+v", got)
	}
	if got.Support[0].Content != "support" || got.Complement[0].Content != "complement" || got.Opposition[0].Content != "opposition" || got.Unclassified[0].Href != "/evidence/"+snapshot || got.OwnerNotes[0].Content != "reflection-first" || got.OwnerNotes[1].Content != "reflection-second" {
		t.Fatalf("comparison = %+v", got)
	}
	if _, err := s.QuestionClaimComparison(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
