package store

import (
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/woyin/orangecast/internal/learningbundle"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
)

func TestHoldRerankBudgetUsesFrozenInputPrice(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	budget := int64(7)
	if err := s.SetOwnerMonthlyBudget(ctx, &budget); err != nil {
		t.Fatal(err)
	}
	in := KnowledgeRerankInput{Config: provider.RerankConfig{Provider: "jina", Model: "reranker"}}
	if err := s.HoldRerankBudget(ctx, "rerank", in); !errors.Is(err, ErrBudgetIncomplete) {
		t.Fatalf("missing estimate: %v", err)
	}
	in.Estimate = &provider.KnowledgeEstimate{InputTokens: 1_000_000, OutputTokens: 1_000_000, InputCentsPerMillion: 7, OutputCentsPerMillion: 500}
	if err := s.HoldRerankBudget(ctx, "rerank", in); !errors.Is(err, ErrBudgetUnpriced) {
		t.Fatalf("unpriced estimate: %v", err)
	}
	if _, err := s.GetJobBudgetReservation(ctx, "rerank"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unpriced reservation: %v", err)
	}
	in.Estimate.PriceKnown = true
	for i := 0; i < 2; i++ {
		if err := s.HoldRerankBudget(ctx, "rerank", in); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.GetJobBudgetReservation(ctx, "rerank")
	if err != nil || got.Operation != "knowledge_rerank" || got.Status != models.BudgetHeld || got.EstimatedCostCents != 7 {
		t.Fatalf("reservation: %+v, %v", got, err)
	}
	if err := s.HoldRerankBudget(ctx, "second-rerank", in); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("over-budget reservation: %v", err)
	}
	if _, err := s.GetJobBudgetReservation(ctx, "second-rerank"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("over-budget reservation persisted: %v", err)
	}
}

func TestCommitQuestionStudyReviewPublishesOnlyAcceptedAnswer(t *testing.T) {
	for _, tc := range []struct {
		verdict, state string
		history        int
	}{
		{"accept", "accepted", 1}, {"reject", "blocked", 0}, {"insufficient", "insufficient", 0},
	} {
		t.Run(tc.verdict, func(t *testing.T) {
			s, turn, generation, in := studyCoverageV4Fixture(t)
			ctx := t.Context()
			material := in.Scope.Materials[0]
			answer := provider.QuestionStudyAnswer{Version: provider.QuestionStudyPromptVersion, State: "answered", SourceClaims: []provider.QuestionStudyClaim{{Text: "来源条件", References: []provider.QuestionStudyReference{{MaterialKey: material.Key, Revision: material.Revision, SegmentIDs: []string{material.Segments[0].SegmentID}}}}}}
			review := provider.QuestionStudyReview{Version: "question-study-review-v1", Verdict: tc.verdict, Reason: "材料与回答检查", Checks: []provider.QuestionStudyClaimCheck{{Key: "source:0", Relevant: true, Supported: true, ConditionsPreserved: true}}}
			if err := s.CommitQuestionStudyReview(ctx, generation.ID, in, review); !errors.Is(err, ErrInvalidEditorialState) {
				t.Fatalf("generation as review: %v", err)
			}
			if err := s.CommitQuestionStudyGeneration(ctx, generation.ID, in, answer); err != nil {
				t.Fatal(err)
			}
			checking, err := s.GetQuestionStudyTurn(ctx, turn.ID)
			if err != nil || checking.CheckJobID == "" || checking.AcceptedJSON != "" {
				t.Fatalf("checking turn: %+v, %v", checking, err)
			}
			execution, err := s.GetJobExecution(ctx, checking.CheckJobID)
			if err != nil {
				t.Fatal(err)
			}
			var reviewInput QuestionStudyJobInput
			if err := json.Unmarshal([]byte(execution.InputSnapshotJSON), &reviewInput); err != nil {
				t.Fatal(err)
			}
			before, err := s.GetQuestionStudySession(ctx, turn.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			badInput := reviewInput
			badInput.Answer = &provider.QuestionStudyAnswer{}
			if err := s.CommitQuestionStudyReview(ctx, checking.CheckJobID, badInput, review); err == nil {
				t.Fatal("invalid answer accepted")
			}
			if err := s.CommitQuestionStudyReview(ctx, "missing", reviewInput, review); !errors.Is(err, ErrNotFound) {
				t.Fatalf("missing review job: %v", err)
			}
			invalid := review
			invalid.Version = "invalid"
			if err := s.CommitQuestionStudyReview(ctx, checking.CheckJobID, reviewInput, invalid); err == nil || !strings.Contains(err.Error(), "invalid question study review") {
				t.Fatalf("invalid review: %v", err)
			}
			if err := s.CommitQuestionStudyReview(ctx, generation.ID, reviewInput, review); !errors.Is(err, ErrConflict) {
				t.Fatalf("wrong job: %v", err)
			}
			unchanged, err := s.GetQuestionStudyTurn(ctx, turn.ID)
			if err != nil || unchanged.State != checking.State || unchanged.AcceptedJSON != "" {
				t.Fatalf("turn changed after rejected review: %+v, %v", unchanged, err)
			}
			if tc.verdict == "accept" {
				for _, fault := range []struct{ table, column string }{{"question_study_turns", "accepted_json"}, {"processing_jobs", "result_json"}, {"question_study_sessions", "revision"}} {
					if _, err := s.DB.ExecContext(ctx, `CREATE TRIGGER fail_review_write BEFORE UPDATE OF `+fault.column+` ON `+fault.table+` BEGIN SELECT RAISE(ABORT,'review write failed'); END`); err != nil {
						t.Fatal(err)
					}
					if err := s.CommitQuestionStudyReview(ctx, checking.CheckJobID, reviewInput, review); err == nil || !strings.Contains(err.Error(), "review write failed") {
						t.Fatalf("%s failure: %v", fault.table, err)
					}
					turnAfterFailure, err := s.GetQuestionStudyTurn(ctx, turn.ID)
					if err != nil || turnAfterFailure.State != checking.State || turnAfterFailure.AcceptedJSON != "" {
						t.Fatalf("%s partially published: %+v, %v", fault.table, turnAfterFailure, err)
					}
					var resultState string
					if err := s.DB.QueryRowContext(ctx, `SELECT result_state FROM processing_jobs WHERE id=?`, checking.CheckJobID).Scan(&resultState); err != nil || resultState == "complete" {
						t.Fatalf("%s partially completed: %q, %v", fault.table, resultState, err)
					}
					if _, err := s.DB.ExecContext(ctx, `DROP TRIGGER fail_review_write`); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := s.CommitQuestionStudyReview(ctx, checking.CheckJobID, reviewInput, review); err != nil {
				t.Fatal(err)
			}
			current, err := s.GetQuestionStudyTurn(ctx, turn.ID)
			if err != nil || current.State != tc.state || (current.AcceptedJSON != "") != (tc.history == 1) {
				t.Fatalf("reviewed turn: %+v, %v", current, err)
			}
			history, err := s.QuestionStudyHistory(ctx, turn.SessionID)
			if err != nil || len(history) != tc.history {
				t.Fatalf("history length: %d, %v", len(history), err)
			}
			if tc.history == 1 {
				var got provider.QuestionStudyAnswer
				if err := json.Unmarshal([]byte(history[0].AcceptedJSON), &got); err != nil || !reflect.DeepEqual(answer, got) {
					t.Fatalf("published answer: %+v, %v", got, err)
				}
				if err := s.CommitQuestionStudyReview(ctx, checking.CheckJobID, reviewInput, review); !errors.Is(err, ErrConflict) {
					t.Fatalf("accepted review replay: %v", err)
				}
			}
			after, err := s.GetQuestionStudySession(ctx, turn.SessionID)
			if err != nil || after.Revision != before.Revision+1 {
				t.Fatalf("session after review: %+v, %v", after, err)
			}
			var resultState, raw string
			if err := s.DB.QueryRowContext(ctx, `SELECT result_state,result_json FROM processing_jobs WHERE id=?`, checking.CheckJobID).Scan(&resultState, &raw); err != nil {
				t.Fatal(err)
			}
			var stored provider.QuestionStudyReview
			if err := json.Unmarshal([]byte(raw), &stored); err != nil || resultState != "complete" || !reflect.DeepEqual(stored, review) {
				t.Fatalf("saved review: %q %+v, %v", resultState, stored, err)
			}
		})
	}
}

func TestRecheckBriefMaterialsForPlanChecksSelectionAndFallback(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	profile, err := s.CreateEditorialProfile(ctx, models.EditorialProfile{Name: "Brief materials"})
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := s.CreateCreationProposal(ctx, models.CreationProposal{EditorialProfileID: profile.ID, WorkingTitle: "A plan", ProposedClaim: "Evidence matters", MaterialIDsJSON: `["ready"]`})
	if err != nil {
		t.Fatal(err)
	}
	for _, point := range []struct{ id, quality, evidence string }{
		{"ready", "ready", "valid"}, {"confirmed", "owner_confirmed", "valid"}, {"stale", "ready", "stale"}, {"excluded", "ready", "valid"}, {"inbox", "candidate", "valid"},
	} {
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO keypoint_index(id,source_type,source_id,source_title,content,citations_json,time_start,time_end,card_version,created_at,quality_status,evidence_status) VALUES (?,'document','source','Source',?,'["seg-1","seg-2"]',0,1,1,'2026-01-01',?,?)`, point.id, point.id, point.quality, point.evidence); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetEditorialRelevance(ctx, models.EditorialRelevance{EditorialProfileID: profile.ID, KeyPointID: "excluded", Assessment: "relevant", OwnerOverride: "excluded"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, plan, reason string }{
		{"explicit array", `["confirmed"]`, ""}, {"selected object", `{"selected":["ready","confirmed"]}`, ""},
		{"empty fallback", `[]`, ""}, {"malformed fallback", `{`, ""},
		{"missing", `["missing"]`, "材料不存在"}, {"quality", `["inbox"]`, "质量未达标"},
		{"stale", `["stale"]`, "材料已陈旧"}, {"excluded", `["ready","excluded"]`, "已被 Owner 排除"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := s.recheckBriefMaterialsForPlan(ctx, proposal.ID, tc.plan)
			tx, txErr := s.DB.BeginTx(ctx, nil)
			if txErr != nil {
				t.Fatal(txErr)
			}
			defer tx.Rollback()
			txErr = s.recheckBriefMaterialsForPlanTx(ctx, tx, proposal.ID, tc.plan)
			for _, check := range []struct {
				name string
				err  error
			}{{"store", err}, {"transaction", txErr}} {
				if tc.reason == "" {
					if check.err != nil {
						t.Fatalf("%s: %v", check.name, check.err)
					}
				} else if !errors.Is(check.err, ErrInvalidEditorialState) || !strings.Contains(check.err.Error(), tc.reason) {
					t.Fatalf("%s plan %s: %v", check.name, tc.plan, check.err)
				}
			}
		})
	}
	if err := s.recheckBriefMaterialsForPlan(ctx, "missing", `["ready"]`); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing proposal: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE creation_proposals SET material_ids_json='["stale"]' WHERE id=?`, proposal.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.recheckBriefMaterialsForPlan(ctx, proposal.ID, `{}`); !errors.Is(err, ErrInvalidEditorialState) || !strings.Contains(err.Error(), "材料已陈旧") {
		t.Fatalf("stale fallback: %v", err)
	}
}

func TestPrepareSelectionFiltersMaterialsAndPreservesInsufficiency(t *testing.T) {
	chosen := provider.KnowledgeTopic{Title: "Practice conditions", Thesis: "Feedback changes outcomes", MaterialIDs: []string{"keep"}, Score: 85, Sufficient: true}
	duplicate := provider.KnowledgeTopic{Title: "Published topic", Thesis: "Published thesis", Score: 100, Sufficient: true}
	insufficient := provider.KnowledgeTopic{Title: "Unsubstantiated topic", Score: 99}
	request := provider.KnowledgeArticleRequest{History: []provider.KnowledgeTopic{duplicate}, Materials: []provider.KnowledgeMaterial{{ID: "discard"}, {ID: "keep", Content: "evidence"}}}
	var commit knowledgeStageCommit
	commit.prepareSelection(request, &provider.KnowledgeArticleResult{Topics: []provider.KnowledgeTopic{duplicate, insufficient, chosen}})
	var persisted provider.KnowledgeTopic
	if err := json.Unmarshal([]byte(commit.topic), &persisted); err != nil || !reflect.DeepEqual(chosen, persisted) || !reflect.DeepEqual(commit.req.Topic, &chosen) || commit.next != "write" || commit.title != chosen.Title || commit.thesis != chosen.Thesis || !reflect.DeepEqual(commit.req.Materials, request.Materials[1:]) {
		t.Fatalf("selection: %+v, %v", commit, err)
	}
	for _, tc := range []struct{ reason, want string }{{"", "选材后依据仍不足，保留材料缺口"}, {"缺少对照材料", "缺少对照材料"}} {
		var commit knowledgeStageCommit
		commit.prepareSelection(request, &provider.KnowledgeArticleResult{Topics: []provider.KnowledgeTopic{duplicate, insufficient}, Reason: tc.reason})
		if commit.status != "insufficient" || commit.reason != tc.want || commit.next != "" || commit.topic != "" || !reflect.DeepEqual(commit.req, request) {
			t.Fatalf("insufficient selection: %+v", commit)
		}
	}
}

func TestLinkExactArticleMaterialOnlyLinksExportedRevision(t *testing.T) {
	export := learningSnapshotExport{snap: learningbundle.Snapshot{Objects: []learningbundle.Object{
		{Kind: "notes", ID: "note", Revision: 1}, {Kind: "notes", ID: "note", Revision: 2}, {Kind: "notes", ID: "shared", Revision: 3},
		{Kind: "keypoints", ID: "shared", Revision: 3}, {Kind: "understandings", ID: "idea", Revision: 4},
	}}}
	article := learningbundle.Object{Kind: "articles", ID: "article", Revision: 1}
	export.linkExactArticleMaterial(&article, "note", "note", 2)
	export.linkExactArticleMaterial(&article, "keypoint", "shared", 3)
	export.linkExactArticleMaterial(&article, "understanding", "idea", 4)
	export.linkExactArticleMaterial(&article, "note", "note", 3)
	export.linkExactArticleMaterial(&article, "note", "../note", 1)
	want := []learningbundle.Link{{Label: "确切引用 note v2", Path: "notes/note-r2.md"}, {Label: "确切引用 shared v3", Path: "keypoints/shared-r3.md"}, {Label: "确切引用 idea v4", Path: "understandings/idea-r4.md"}}
	if !slices.Equal(article.Links, want) {
		t.Fatalf("links: %+v; want %+v", article.Links, want)
	}
}

func TestSourceStageStatusesTrackNarrationAndFreezeRetryVersion(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const sourceType = models.SourceEpisode
	id := seedSnapshotEpisode(t, s)
	seedSnapshotTranscript(t, s, sourceType, id, "Narration evidence")
	if _, _, err := s.RetryStageJob(ctx, sourceType, id, "narration"); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("narration without highlights: %v", err)
	}
	if _, _, err := s.RetryStageJob(ctx, sourceType, id, "unknown"); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("unknown stage: %v", err)
	}
	analysis, created, err := s.RetryStageJob(ctx, sourceType, id, "knowledge")
	if err != nil || !created || analysis.JobType != models.JobAnalyze {
		t.Fatalf("knowledge admission: %+v, %t, %v", analysis, created, err)
	}
	card, err := s.CreateArtifactVersion(ctx, sourceType, id, KindKnowledgeCard, "fixture", "m", "1", analysis.ID, `{"title":"Card"}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentVersion(ctx, sourceType, id, KindKnowledgeCard, card); err != nil {
		t.Fatal(err)
	}
	highlight, created, err := s.RetryStageJob(ctx, sourceType, id, "highlight")
	if err != nil || !created || highlight.JobType != models.JobHighlight {
		t.Fatalf("highlight admission: %+v, %t, %v", highlight, created, err)
	}
	wantNarration := func(status, detail, job string) {
		t.Helper()
		stages, err := s.SourceStageStatuses(ctx, sourceType, id)
		if err != nil || len(stages) != 3 {
			t.Fatalf("stages: %+v, %v", stages, err)
		}
		got := stages[2]
		if got.Stage != "narration" || got.Status != status || !strings.Contains(got.Detail, detail) || got.LastJobID != job {
			t.Fatalf("narration: %+v, want %s %q %q", got, status, detail, job)
		}
	}
	wantNarration("waiting", "等待高光", "")
	version, err := s.CreateArtifactVersion(ctx, sourceType, id, KindHighlight, "fixture", "m", "1", highlight.ID, `{"highlights":[{"id":"one","gist":"First"},{"id":"two","gist":"Second"},{"id":"skip","gist":""}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentVersion(ctx, sourceType, id, KindHighlight, version); err != nil {
		t.Fatal(err)
	}
	wantNarration("pending", "尚未合成", "")
	h, err := s.GetCurrentVersion(ctx, sourceType, id, KindHighlight)
	if err != nil {
		t.Fatal(err)
	}
	for _, first := range []bool{true, false} {
		job, created, err := s.RetryStageJob(ctx, sourceType, id, "narration")
		if err != nil || created != first || job.JobType != models.JobNarration {
			t.Fatalf("narration admission: %+v, %t, %v", job, created, err)
		}
		execution, err := s.GetJobExecution(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		var frozen struct {
			Version int    `json:"highlight_version"`
			ID      string `json:"highlight_version_id"`
		}
		if err := json.Unmarshal([]byte(execution.InputSnapshotJSON), &frozen); err != nil || frozen.Version != version || frozen.ID != h.ID {
			t.Fatalf("frozen highlight: %+v, %v", frozen, err)
		}
		wantNarration("running", "解说合成中", job.ID)
		if !first {
			if _, err := s.MarkJobRunning(ctx, job.ID); err != nil {
				t.Fatal(err)
			}
			if err := s.MarkJobFailed(ctx, job.ID, "解说引擎不可用"); err != nil {
				t.Fatal(err)
			}
			wantNarration("failed", "解说引擎不可用", job.ID)
			if _, err := s.DB.ExecContext(ctx, `DELETE FROM processing_jobs WHERE id=?`, job.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, point := range []string{"one", "two"} {
		if _, err := s.CreateNarration(ctx, sourceType, id, point, "voice", "model", point+".mp3", 1, 5, "fixture"); err != nil {
			t.Fatal(err)
		}
		if point == "one" {
			wantNarration("partial", "解说部分缺失", "")
		} else {
			wantNarration("ready", "解说可用", "")
		}
	}
}

func TestUpdateEpisodeChaptersPreservesExistingOnInvalidInput(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	id := seedEpisodeForArtifact(t, s)
	end := 60.0
	chapters := []models.ShownotesChapter{{Title: "Introduction", StartSeconds: 0, EndSeconds: &end, Source: "shownotes", Version: "1"}, {Title: "Discussion", StartSeconds: end}}
	if err := s.UpdateEpisodeChapters(ctx, id, chapters); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateEpisodeChapters(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateEpisodeChapters(ctx, id, []models.ShownotesChapter{{Title: "invalid", StartSeconds: math.NaN()}}); err == nil || !strings.Contains(err.Error(), "unsupported value") {
		t.Fatalf("invalid chapter: %v", err)
	}
	if err := s.UpdateEpisodeChapters(ctx, "missing", chapters); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing episode: %v", err)
	}
	got, err := s.GetEpisodeByID(ctx, id)
	if err != nil || !reflect.DeepEqual(got.Chapters, chapters) {
		t.Fatalf("saved chapters: %+v, %v", got, err)
	}
}

func TestApplyOfflineOperationRejectsInvalidEnvelopeBeforeWriting(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const session = "hashed-owner-session-round2"
	device, err := s.EnableOfflineDevice(ctx, session, "11111111-1111-4111-8111-111111111112")
	if err != nil {
		t.Fatal(err)
	}
	id, snap := offlineTestSource(t, s)
	offlineTestPack(t, s, session, device.Namespace, id, snap)
	valid := OfflineOperation{SchemaVersion: 1, Namespace: device.Namespace, EditedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).Unix(), UUID: "22222222-2222-4222-8222-222222222222", Kind: "organizing_draft", SourceType: models.SourceEpisode, SourceID: id, SnapshotID: snap, Payload: json.RawMessage(`{"content":"Owner draft"}`)}
	for _, tc := range []struct {
		name string
		edit func(*OfflineOperation)
	}{
		{"invalid payload", func(o *OfflineOperation) { o.Payload = json.RawMessage(`{`) }},
		{"negative revision", func(o *OfflineOperation) { o.ExpectedRevision = -1 }},
		{"unknown kind", func(o *OfflineOperation) { o.Kind = "unknown" }},
		{"empty draft", func(o *OfflineOperation) { o.Payload = json.RawMessage(`{"content":" "}`) }},
		{"wrong hash", func(o *OfflineOperation) { o.PayloadHash = "invalid" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := valid
			tc.edit(&op)
			if op.PayloadHash == "" {
				op.PayloadHash = OfflineOperationHash(op)
			}
			got, err := s.ApplyOfflineOperation(ctx, session, device.Namespace, op)
			if got != nil || !errors.Is(err, ErrInvalidEditorialState) {
				t.Fatalf("receipt: %+v, %v", got, err)
			}
		})
	}
	drafts, err := s.ListOfflineOrganizingDrafts(ctx)
	if err != nil || len(drafts) != 0 {
		t.Fatalf("invalid operations wrote drafts: %+v, %v", drafts, err)
	}
	valid.PayloadHash = OfflineOperationHash(valid)
	receipt, err := s.ApplyOfflineOperation(ctx, session, device.Namespace, valid)
	if err != nil || receipt.Revision != 1 {
		t.Fatalf("valid operation could not reuse UUID: %+v, %v", receipt, err)
	}
	draft, err := s.GetOfflineOrganizingDraft(ctx, receipt.ObjectID)
	if err != nil || draft.Content != "Owner draft" || !draft.SourceAvailable {
		t.Fatalf("draft: %+v, %v", draft, err)
	}
}

func TestListeningQueueReorderRollsBackWhenLaterEntryIsMissing(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	id := seedEpisodeForArtifact(t, s)
	upload, err := s.CreateUpload(ctx, "queue.mp3", "audio/mpeg", 10)
	if err != nil {
		t.Fatal(err)
	}
	queue, err := s.GetListeningQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	queue = queueChange(t, s, queue, ListeningQueueChange{Action: "add", SourceType: models.SourceEpisode, SourceID: id, Mode: "original"})
	queue = queueChange(t, s, queue, ListeningQueueChange{Action: "add", SourceType: models.SourceUpload, SourceID: upload.ID, Mode: "original"})
	first, second := queue.Items[0].ID, queue.Items[1].ID
	for _, tc := range []struct {
		name   string
		change ListeningQueueChange
		want   error
	}{
		{"missing", ListeningQueueChange{Action: "reorder", Order: []string{second, "missing"}}, ErrConflict},
		{"duplicate", ListeningQueueChange{Action: "reorder", Order: []string{second, second}}, ErrInvalidEditorialState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.ChangeListeningQueue(ctx, queue.Revision, tc.change); !errors.Is(err, tc.want) {
				t.Fatalf("queue change: %v", err)
			}
			current, err := s.GetListeningQueue(ctx)
			if err != nil || !reflect.DeepEqual(current, queue) {
				t.Fatalf("failed edit changed queue: %+v, %v", current, err)
			}
		})
	}
	if err := s.ArchiveSource(ctx, models.SourceUpload, upload.ID, true); err != nil {
		t.Fatal(err)
	}
	current, err := s.GetListeningQueue(ctx)
	if err != nil || len(current.Items) != 2 || current.Items[0].ID != first || current.Items[1].Available {
		t.Fatalf("archived queue: %+v, %v", current, err)
	}
	if _, err := s.ChangeListeningQueue(ctx, current.Revision, ListeningQueueChange{Action: "play", ItemID: second}); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("played archived upload: %v", err)
	}
}

func TestChangeEvidenceGapRollsBackWhenHistoryCannotBeWritten(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	q, err := s.CreateLearningQuestion(ctx, LearningQuestion{Body: "When does feedback help?", Goal: "Find counterexamples"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateEvidenceGap(ctx, "question", q.ID, q.Revision+1, "practice", "owner", "Find an example", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale parent revision: %v", err)
	}
	gap, err := s.CreateEvidenceGap(ctx, "question", q.ID, q.Revision, "practice", "owner", "Find an example", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `CREATE TRIGGER reject_gap_history BEFORE INSERT ON evidence_gap_operations BEGIN SELECT RAISE(ABORT,'history unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeEvidenceGap(ctx, "question", q.ID, gap.ID, q.Revision, gap.Revision, "helpful", "Useful example"); err == nil || !strings.Contains(err.Error(), "history unavailable") {
		t.Fatalf("history write failure: %v", err)
	}
	current, err := s.ListEvidenceGaps(ctx, "question", q.ID)
	if err != nil || len(current) != 1 || current[0].ID != gap.ID || current[0].State != gap.State || current[0].Revision != gap.Revision {
		t.Fatalf("partially saved gap: %+v, %v", current, err)
	}
	history, err := s.ListEvidenceGapOperations(ctx, gap.ID)
	if err != nil || len(history) != 0 {
		t.Fatalf("partially saved history: %+v, %v", history, err)
	}
	if _, err := s.DB.ExecContext(ctx, `DROP TRIGGER reject_gap_history`); err != nil {
		t.Fatal(err)
	}
	saved, err := s.ChangeEvidenceGap(ctx, "question", q.ID, gap.ID, q.Revision, gap.Revision, "helpful", "Useful example")
	if err != nil || saved.State != "helpful" || saved.Revision != gap.Revision+1 {
		t.Fatalf("gap on retry: %+v, %v", saved, err)
	}
}

func TestQuestionStudyKeypointReferencesRejectStaleAndChangedCitations(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	doc, err := s.CreatePastedDocument(ctx, "Review source", "First supporting paragraph.\n\nSecond supporting paragraph.")
	if err != nil {
		t.Fatal(err)
	}
	segments := DocumentSegments(doc)
	if len(segments) != 2 {
		t.Fatalf("document segments: %+v", segments)
	}
	ids := []string{segments[0].ID, segments[1].ID}
	raw, err := json.Marshal(ids)
	if err != nil {
		t.Fatal(err)
	}
	point, err := s.CreateManualKeyPoint(ctx, KeyPointRow{SourceType: models.SourceDocument, SourceID: doc.ID, SourceTitle: doc.Title, Content: "Two supporting paragraphs", CitationsJSON: string(raw), TimeStart: 1, TimeEnd: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetKeyPointQualityStatus(ctx, point.ID, models.KeyPointReady); err != nil {
		t.Fatal(err)
	}
	hit := KnowledgeSearchHit{Kind: "keypoint", ObjectID: point.ID}
	refs, snapshot, err := s.questionStudyMaterialReferences(ctx, hit)
	if err != nil || snapshot != "" || !slices.Equal(refs, ids) {
		t.Fatalf("keypoint references: %v %q, %v", refs, snapshot, err)
	}
	material := provider.QuestionStudyMaterial{Kind: "keypoint", Segments: []provider.KnowledgeEvidenceSegment{{SegmentID: ids[0]}, {SegmentID: ids[1]}}}
	if err := checkQuestionStudyMaterialReferences(ctx, s.DB, point.ID, material); err != nil {
		t.Fatalf("unchanged references: %v", err)
	}
	for _, tc := range []struct {
		name     string
		segments []provider.KnowledgeEvidenceSegment
	}{
		{"missing segment", material.Segments[:1]},
		{"changed order", []provider.KnowledgeEvidenceSegment{material.Segments[1], material.Segments[0]}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := material
			changed.Segments = tc.segments
			if err := checkQuestionStudyMaterialReferences(ctx, s.DB, point.ID, changed); !errors.Is(err, ErrConflict) {
				t.Fatalf("changed references: %v", err)
			}
		})
	}
	missing := hit
	missing.ObjectID = "missing"
	if _, _, err := s.questionStudyMaterialReferences(ctx, missing); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing point: %v", err)
	}
	if err := s.MarkKeyPointStale(ctx, point.ID, "Evidence was withdrawn"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.questionStudyMaterialReferences(ctx, hit); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale point: %v", err)
	}
}

func TestRunControlDoesNotResumeQueuedRunWithRemoteCall(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	id := seedRun(t, s, "remote-started", `{"stage":"write"}`)
	if err := s.ChangeRunControl(ctx, "job", id, "resume_queue", "Already active", "33333333-3333-4333-8333-333333333331", 1, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("resume active run: %v", err)
	}
	if err := s.ChangeRunControl(ctx, "job", id, "stop", "Stop before retry", "33333333-3333-4333-8333-333333333332", 1, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE processing_jobs SET remote_call_started=1 WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if err := s.ChangeRunControl(ctx, "job", id, "resume_queue", "Cannot replay paid work", "33333333-3333-4333-8333-333333333333", 2, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("resume after remote call: %v", err)
	}
	if err := s.CheckRunControl(ctx, id); !errors.Is(err, ErrRunControlled) {
		t.Fatalf("stopped run became runnable: %v", err)
	}
	var revision int
	if err := s.DB.QueryRowContext(ctx, `SELECT control_revision FROM processing_jobs WHERE id=?`, id).Scan(&revision); err != nil || revision != 2 {
		t.Fatalf("control revision: %d, %v", revision, err)
	}
	if err := s.ChangeRunControl(ctx, "direction", "knowledge_article:missing", "pause", "No such direction", "33333333-3333-4333-8333-333333333334", 1, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing direction: %v", err)
	}
}

func TestListResearchNeedsScopesAndPrioritizesOpenItems(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	makeProposal := func(name string) (string, string) {
		t.Helper()
		profile, err := s.CreateEditorialProfile(ctx, models.EditorialProfile{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		p, err := s.CreateCreationProposal(ctx, models.CreationProposal{EditorialProfileID: profile.ID, WorkingTitle: "Feedback", ProposedClaim: "Timing matters"})
		if err != nil {
			t.Fatal(err)
		}
		return profile.ID, p.ID
	}
	addNeed := func(proposalID, question string) *models.ResearchNeed {
		t.Helper()
		need, err := s.CreateResearchNeed(ctx, models.ResearchNeed{CreationProposalID: proposalID, Severity: "blocking", Question: question})
		if err != nil {
			t.Fatal(err)
		}
		return need
	}
	profile, proposal := makeProposal("A")
	_, other := makeProposal("B")
	open := addNeed(proposal, "What are the counterexamples?")
	resolved := addNeed(proposal, "What is the evidence?")
	addNeed(other, "Different profile")
	doc, err := s.CreatePastedDocument(ctx, "Feedback report", "An observed result.")
	if err != nil {
		t.Fatal(err)
	}
	segment := DocumentSegments(doc)[0].ID
	if err := s.ResolveResearchNeedWithEvidence(ctx, resolved.ID, models.SourceDocument, doc.ID, doc.Version, segment); err != nil {
		t.Fatal(err)
	}
	needs, err := s.ListResearchNeeds(ctx, profile)
	if err != nil || len(needs) != 2 || needs[0].ID != open.ID || needs[0].Status != "open" || needs[1].ID != resolved.ID || needs[1].Status != "resolved" {
		t.Fatalf("profile needs: %+v, %v", needs, err)
	}
	got := needs[1]
	if got.ResolutionSourceType != models.SourceDocument || got.ResolutionSourceID != doc.ID || got.ResolutionVersion != doc.Version || got.ResolutionDetail != segment || !got.ResolutionOwnerConfirm || got.ResolutionInvalidated {
		t.Fatalf("resolution: %+v", got)
	}
}

func TestQuestionStudyNoteReferencesRequireCapturedSnapshot(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	id := seedSnapshotEpisode(t, s)
	version := seedSnapshotTranscript(t, s, models.SourceEpisode, id, "Supporting transcript")
	snapshot, err := s.FreezeSourceSnapshot(ctx, models.SourceEpisode, id)
	if err != nil {
		t.Fatal(err)
	}
	anchor, err := json.Marshal(models.NoteAnchor{SnapshotID: snapshot.ID, Version: version, SegmentIDs: []string{"seg-0001"}})
	if err != nil {
		t.Fatal(err)
	}
	note, err := s.CreateOwnerNote(ctx, models.OwnerNote{SourceType: string(models.SourceEpisode), SourceID: id, Kind: "source_note", Content: "Remember the conditions", CitationsJSON: `["seg-0001"]`, AnchorJSON: string(anchor)})
	if err != nil {
		t.Fatal(err)
	}
	hit := KnowledgeSearchHit{Kind: "source_note", ObjectID: note.ID, Revision: note.Revision}
	refs, captured, err := s.questionStudyMaterialReferences(ctx, hit)
	if err != nil || captured != snapshot.ID || !slices.Equal(refs, []string{"seg-0001"}) {
		t.Fatalf("captured references: %v %q, %v", refs, captured, err)
	}
	hit.Revision++
	if _, _, err := s.questionStudyMaterialReferences(ctx, hit); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed revision: %v", err)
	}
	material := provider.QuestionStudyMaterial{Kind: "source_note", SnapshotID: snapshot.ID, Segments: []provider.KnowledgeEvidenceSegment{{SegmentID: "seg-0001"}}}
	if err := checkQuestionStudyMaterialReferences(ctx, s.DB, note.ID, material); err != nil {
		t.Fatalf("captured snapshot: %v", err)
	}
	material.SnapshotID = "other-version"
	if err := checkQuestionStudyMaterialReferences(ctx, s.DB, note.ID, material); !errors.Is(err, ErrConflict) {
		t.Fatalf("substituted snapshot: %v", err)
	}
	if err := checkQuestionStudyMaterialReferences(ctx, s.DB, "missing", material); err == nil {
		t.Fatal("missing note accepted")
	}
}

func TestListeningExcerptIdentityRejectsWrongBindingAndMarksReplacedAudioUnavailable(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	id, snapshot := seedLearningExcerpt(t, s)
	excerpt, err := s.CreateLearningExcerpt(ctx, snapshot, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	q, err := s.GetListeningQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	change := ListeningQueueChange{Action: "add", Mode: "excerpt", SourceType: models.SourceEpisode, SourceID: id, ExcerptID: excerpt.ID}
	wrong := change
	wrong.SourceID = "different"
	if _, err := s.ChangeListeningQueue(ctx, q.Revision, wrong); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("wrong excerpt source: %v", err)
	}
	wrong = change
	wrong.ExcerptID = "missing"
	if _, err := s.ChangeListeningQueue(ctx, q.Revision, wrong); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing excerpt: %v", err)
	}
	identity := models.ListeningQueueItem{Mode: "excerpt", SourceType: models.SourceEpisode, SourceID: id, ExcerptID: excerpt.ID, AudioSHA256: excerpt.AudioSHA256}
	invalid := identity
	invalid.PlanID = "unrelated-plan"
	if _, err := s.CheckListeningIdentity(ctx, invalid); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("excerpt bound to plan: %v", err)
	}
	current, err := s.CheckListeningIdentity(ctx, identity)
	if err != nil || !current.Available || current.SnapshotID != snapshot || !slices.Equal(current.SegmentIDs, excerpt.SegmentIDs) || current.StartSeconds != excerpt.StartSeconds || current.EndSeconds != excerpt.EndSeconds {
		t.Fatalf("excerpt identity: %+v, %v", current, err)
	}
	if err := s.UpsertEvidenceAudio(ctx, models.SourceEpisode, id, "replacement.mp3", "mp3", 100, "replacement-sha"); err != nil {
		t.Fatal(err)
	}
	current, err = s.CheckListeningIdentity(ctx, identity)
	if err != nil || current.Available || current.Reason == "" || current.AudioSHA256 != excerpt.AudioSHA256 {
		t.Fatalf("invalidated excerpt identity: %+v, %v", current, err)
	}
	if _, err := s.ChangeListeningQueue(ctx, q.Revision, change); !errors.Is(err, ErrSnapshotInvalidated) && !errors.Is(err, ErrConflict) {
		t.Fatalf("queued invalidated excerpt: %v", err)
	}
	after, err := s.GetListeningQueue(ctx)
	if err != nil || !reflect.DeepEqual(after, q) {
		t.Fatalf("failed additions changed queue: %+v, %v", after, err)
	}
}
