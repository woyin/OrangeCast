package store

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
)

func TestGetAndDismissBoundaryCalibration(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	_, snapshotID := seedLearningExcerpt(t, s)
	excerpt, err := s.CreateLearningExcerpt(ctx, snapshotID, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := BoundaryCalibrationCommand{ExcerptID: excerpt.ID, ProposedSegments: []string{"b", "c"}, Provider: "pod", Model: "model", Rationale: "Include the final example"}
	proposal, err := s.CreateBoundaryCalibration(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetBoundaryCalibration(ctx, proposal.ID)
	if err != nil || got.Status != "proposed" || got.ExcerptID != excerpt.ID || got.Rationale != cmd.Rationale || got.CostCents != nil || !slices.Equal(got.BaseSegmentIDs, excerpt.SegmentIDs) || !slices.Equal(got.ProposedSegmentIDs, cmd.ProposedSegments) || got.ProposedStartSeconds != 30 || got.ProposedEndSeconds != 50 {
		t.Fatalf("stored proposal = %+v, err = %v", got, err)
	}
	if _, err := s.GetBoundaryCalibration(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing proposal: %v", err)
	}
	if err := s.DismissBoundaryCalibration(ctx, proposal.ID); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetBoundaryCalibration(ctx, proposal.ID)
	if err != nil || got.Status != "dismissed" || !slices.Equal(got.ProposedSegmentIDs, cmd.ProposedSegments) {
		t.Fatalf("dismissed proposal = %+v, err = %v", got, err)
	}
	if err := s.DismissBoundaryCalibration(ctx, proposal.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second dismissal: %v", err)
	}
	if _, err := s.AdoptBoundaryCalibration(ctx, proposal.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("adoption after dismissal: %v", err)
	}
	current, err := s.GetLearningExcerpt(ctx, excerpt.ID)
	if err != nil || current.StartSeconds != excerpt.StartSeconds || current.EndSeconds != excerpt.EndSeconds || !slices.Equal(current.SegmentIDs, excerpt.SegmentIDs) {
		t.Fatalf("excerpt after dismissal = %+v, err = %v", current, err)
	}
}

func TestGetJobBudgetReservationReadsCurrentState(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const jobID = "budget-lookup"
	if _, err := s.GetJobBudgetReservation(ctx, jobID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing reservation: %v", err)
	}
	budget := int64(100)
	if err := s.SetOwnerMonthlyBudget(ctx, &budget); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelPrice(ctx, models.ModelPrice{Provider: "pod", Model: "writer", InputCentsPerMillion: 7}); err != nil {
		t.Fatal(err)
	}
	held, err := s.HoldBudget(ctx, jobID, "write", false, "pod", "writer", 1_000_000, 0)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetJobBudgetReservation(ctx, jobID)
	if err != nil || got.ID != held.ID || got.JobID != jobID || got.Operation != "write" || got.Status != models.BudgetHeld || got.EstimatedCostCents != 7 || got.ActualCostCents != nil || got.SettledAt != nil {
		t.Fatalf("hold = %+v, err = %v", got, err)
	}
	if err := s.SettleBudget(ctx, jobID, 4); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetJobBudgetReservation(ctx, jobID)
	if err != nil || got.ID != held.ID || got.Status != models.BudgetSettled || got.EstimatedCostCents != 7 || got.ActualCostCents == nil || *got.ActualCostCents != 4 || got.SettledAt == nil {
		t.Fatalf("settled hold = %+v, err = %v", got, err)
	}
}

func TestEnqueuePracticeReviewJobFreezesTranscriptAndDeduplicates(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	episode := seedIntentEpisode(t, s, "practice-coverage")
	enqueue := func(limit int, suffix string) (*models.ProcessingJob, error) {
		return s.EnqueuePracticeReviewJob(ctx, models.SourceEpisode, episode, limit, suffix)
	}
	if _, err := enqueue(4, ""); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("enqueue without transcript: %v", err)
	}
	seedSnapshotTranscript(t, s, models.SourceEpisode, episode, "First transcript")
	transcript, err := s.GetCurrentVersion(ctx, models.SourceEpisode, episode, KindTranscript)
	if err != nil {
		t.Fatal(err)
	}
	first, err := enqueue(4, "")
	if err != nil || first.JobType != models.JobPracticeReview {
		t.Fatalf("practice job = %+v, err = %v", first, err)
	}
	replay, err := enqueue(8, "")
	if err != nil || replay.ID != first.ID {
		t.Fatalf("replayed practice job = %+v, err = %v", replay, err)
	}
	regeneration, err := enqueue(8, "regenerate")
	if err != nil || regeneration.ID == first.ID {
		t.Fatalf("regenerated practice job = %+v, err = %v", regeneration, err)
	}
	execution, err := s.GetJobExecution(ctx, replay.ID)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		Version   int    `json:"transcript_version"`
		VersionID string `json:"transcript_version_id"`
		Limit     int    `json:"limit"`
	}
	if err := json.Unmarshal([]byte(execution.InputSnapshotJSON), &snapshot); err != nil || snapshot.Version != transcript.Version || snapshot.VersionID != transcript.ID || snapshot.Limit != 4 {
		t.Fatalf("practice snapshot = %+v, err = %v", snapshot, err)
	}
	seedSnapshotTranscript(t, s, models.SourceEpisode, episode, "Updated transcript")
	next, err := enqueue(4, "")
	if err != nil || next.ID == first.ID || next.ID == regeneration.ID {
		t.Fatalf("practice job for updated transcript = %+v, err = %v", next, err)
	}
}

func TestEnqueueTranslateJobKeysIntentsByLanguage(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	episode := seedIntentEpisode(t, s, "translate-coverage")
	enqueue := func(language, suffix string) (*models.ProcessingJob, error) {
		return s.EnqueueTranslateJob(ctx, models.SourceEpisode, episode, language, suffix)
	}
	if _, err := enqueue("fr", ""); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("enqueue without transcript: %v", err)
	}
	seedSnapshotTranscript(t, s, models.SourceEpisode, episode, "Text to translate")
	transcript, err := s.GetCurrentVersion(ctx, models.SourceEpisode, episode, KindTranscript)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enqueue("  ", ""); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("blank language: %v", err)
	}
	first, err := enqueue(" fr ", "")
	if err != nil || first.JobType != models.JobTranslate {
		t.Fatalf("translation job = %+v, err = %v", first, err)
	}
	replay, err := enqueue("fr", "")
	if err != nil || replay.ID != first.ID {
		t.Fatalf("replayed translation job = %+v, err = %v", replay, err)
	}
	other, err := enqueue("de", "")
	if err != nil || other.ID == first.ID {
		t.Fatalf("other language job = %+v, err = %v", other, err)
	}
	regeneration, err := enqueue("fr", "regenerate")
	if err != nil || regeneration.ID == first.ID || regeneration.ID == other.ID {
		t.Fatalf("regenerated translation job = %+v, err = %v", regeneration, err)
	}
	execution, err := s.GetJobExecution(ctx, replay.ID)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		Version   int    `json:"transcript_version"`
		VersionID string `json:"transcript_version_id"`
		Language  string `json:"target_language"`
	}
	if err := json.Unmarshal([]byte(execution.InputSnapshotJSON), &snapshot); err != nil || snapshot.Version != transcript.Version || snapshot.VersionID != transcript.ID || snapshot.Language != "fr" {
		t.Fatalf("translation snapshot = %+v, err = %v", snapshot, err)
	}
}

func TestFreezeArticleQualityEstimateUsesStagePrice(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	req := provider.KnowledgeArticleRequest{
		Stage: "discover", PromptVersion: provider.KnowledgeArticlePromptVersion,
		StageConfigs: provider.FreezeKnowledgeStageConfigs(map[string]string{"discover": "discovery"}),
	}
	if err := s.FreezeArticleQualityEstimate(ctx, "pod", "fallback", &req); err != nil {
		t.Fatal(err)
	}
	unknown := req.Estimate
	if unknown == nil || unknown.PriceKnown || unknown.CostCents != nil || unknown.InputFingerprint == "" || unknown.InputTokens <= 0 || unknown.OutputTokens != 2048 {
		t.Fatalf("unpriced estimate = %+v", unknown)
	}
	price := models.ModelPrice{Provider: "pod", Model: "discovery", InputCentsPerMillion: 1_000_000, OutputCentsPerMillion: 2_000_000}
	if err := s.SetModelPrice(ctx, price); err != nil {
		t.Fatal(err)
	}
	if err := s.FreezeArticleQualityEstimate(ctx, "pod", "fallback", &req); err != nil {
		t.Fatal(err)
	}
	priced := req.Estimate
	wantCost := int64(unknown.InputTokens + 2*unknown.OutputTokens)
	if priced == nil || !priced.PriceKnown || priced.CostCents == nil || *priced.CostCents != wantCost || priced.PriceUpdatedAt == "" || priced.InputFingerprint != unknown.InputFingerprint {
		t.Fatalf("priced estimate = %+v, want cost %d", priced, wantCost)
	}
}

func TestListArticleQualityCasesKeepsRetiredVersions(t *testing.T) {
	s, article, _, _ := readyKnowledgeRevisionFixture(t)
	ctx := t.Context()
	cases, err := s.ListArticleQualityCases(ctx)
	if err != nil || len(cases) != 0 {
		t.Fatalf("initial cases = %+v, err = %v", cases, err)
	}
	revision, err := s.GetKnowledgeRevision(ctx, article.ID, article.WorkingRevision)
	if err != nil {
		t.Fatal(err)
	}
	feedbackID, err := s.RecordArticleQualityFeedback(ctx, article.ID, revision.Revision, -1, revision.ContentHash, "", "useful", "Explain when the result applies")
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.AcceptArticleQualityCase(ctx, feedbackID, uuid.NewString(), 0, "State the conditions")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.AcceptArticleQualityCase(ctx, feedbackID, uuid.NewString(), first.Version, "Give a counterexample")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RetireArticleQualityCase(ctx, second.ID, second.Version); err != nil {
		t.Fatal(err)
	}
	cases, err = s.ListArticleQualityCases(ctx)
	if err != nil || len(cases) != 2 {
		t.Fatalf("cases = %+v, err = %v", cases, err)
	}
	byID := map[string]*ArticleQualityCase{cases[0].ID: cases[0], cases[1].ID: cases[1]}
	old, retired := byID[first.ID], byID[second.ID]
	if old == nil || old.Version != 1 || old.Expected != "State the conditions" || old.Fingerprint == "" || old.Fingerprint != first.Fingerprint || old.InputJSON == "" || old.InputJSON != first.InputJSON {
		t.Fatalf("first case = %+v", old)
	}
	if retired == nil || retired.Version != 2 || retired.FeedbackID != feedbackID || retired.Expected != "Give a counterexample" || retired.State != "retired" {
		t.Fatalf("retired case = %+v", retired)
	}
}

func TestPendingAutomaticKnowledgeUpdatesOmitsChangedParentAndPrivateInput(t *testing.T) {
	s, article, proposal, _ := updateProposalFixture(t)
	ctx := t.Context()
	pending, err := s.PendingAutomaticKnowledgeUpdates(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending proposals = %+v, err = %v", pending, err)
	}
	got := pending[0]
	if got.ID != proposal.ID || got.ArticleID != article.ID || got.ArticleTitle != article.Title || got.ParentRevision != proposal.ParentRevision || got.InputJSON != "{}" || proposal.InputJSON == "{}" {
		t.Fatalf("pending projection = %+v", got)
	}
	if err := s.MarkKnowledgeUpdateParentChanged(ctx, proposal.ID); err != nil {
		t.Fatal(err)
	}
	pending, err = s.PendingAutomaticKnowledgeUpdates(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending proposals after parent change = %+v, err = %v", pending, err)
	}
	got, err = s.GetKnowledgeUpdateProposal(ctx, proposal.ID)
	if err != nil || got.State != "parent_changed" || got.Reason == "" || got.InputJSON != proposal.InputJSON {
		t.Fatalf("changed-parent proposal = %+v, err = %v", got, err)
	}
}

func TestKnowledgeArticleForQuestionRequiresConfirmedCurrentGoal(t *testing.T) {
	s, article, req, _ := readyKnowledgeRevisionFixture(t)
	ctx := t.Context()
	question := createQuestion(t, s)
	if _, err := s.KnowledgeArticleForQuestion(ctx, article.ProfileID, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing question: %v", err)
	}
	revision, err := s.GetKnowledgeRevision(ctx, article.ID, article.WorkingRevision)
	if err != nil {
		t.Fatal(err)
	}
	var blocks []provider.KnowledgeBlock
	if err := json.Unmarshal([]byte(revision.BlocksJSON), &blocks); err != nil {
		t.Fatal(err)
	}
	req.Question, err = s.FreezeLearningQuestion(ctx, question.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := s.SaveKnowledgeDraft(ctx, article.ID, revision.Revision, article.Title, blocks, req)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.KnowledgeArticleForQuestion(ctx, article.ProfileID, question.ID); err != nil || got != nil {
		t.Fatalf("unlinked draft = %+v, err = %v", got, err)
	}
	question = questionChange(t, s, question, LearningQuestionChange{Action: "link", Link: provider.LearningQuestionLink{Kind: "article", ObjectID: article.ID}})
	got, err := s.KnowledgeArticleForQuestion(ctx, article.ProfileID, question.ID)
	if err != nil || got == nil || got.ID != article.ID || got.WorkingRevision != draft.Revision {
		t.Fatalf("linked draft = %+v, err = %v", got, err)
	}
	if got, err := s.KnowledgeArticleForQuestion(ctx, "other-profile", question.ID); err != nil || got != nil {
		t.Fatalf("other profile = %+v, err = %v", got, err)
	}
	question = questionChange(t, s, question, LearningQuestionChange{Action: "edit", Body: question.Body, Goal: "A different learning goal"})
	if got, err := s.KnowledgeArticleForQuestion(ctx, article.ProfileID, question.ID); err != nil || got != nil {
		t.Fatalf("old goal = %+v, err = %v", got, err)
	}
}

func TestListQuestionStudySessionsFiltersAndOrders(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	question := createQuestion(t, s)
	otherQuestion := createQuestion(t, s)
	first, err := s.StartQuestionStudySession(ctx, question.ID, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.StartQuestionStudySession(ctx, question.ID, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartQuestionStudySession(ctx, otherQuestion.ID, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	// Set distinct update times so ordering does not depend on wall-clock precision.
	if _, err := s.DB.ExecContext(ctx, `UPDATE question_study_sessions SET updated_at=CASE id WHEN ? THEN '2026-01-01' ELSE '2026-01-02' END WHERE question_id=?`, first.ID, question.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListQuestionStudySessions(ctx, question.ID)
	if err != nil || len(got) != 2 || got[0].ID != second.ID || got[1].ID != first.ID {
		t.Fatalf("ordered sessions = %+v, err = %v", got, err)
	}
	for _, session := range got {
		if session.Revision != 1 || session.QuestionID != question.ID || session.CreatedAt == "" {
			t.Fatalf("session projection = %+v", session)
		}
	}
	if got, err := s.ListQuestionStudySessions(ctx, "missing"); err != nil || len(got) != 0 {
		t.Fatalf("missing question sessions = %+v, err = %v", got, err)
	}
}

func TestEnrollPracticeQuestionInReviewUsesFrozenCitations(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	episode, snapshotID := seedLearningExcerpt(t, s)
	_, segments, _, err := s.SnapshotContent(ctx, snapshotID)
	if err != nil {
		t.Fatal(err)
	}
	questions, err := s.ReplaceReviewQuestions(ctx, models.SourceEpisode, episode, "Practice episode", 1, []provider.PracticeItem{{Question: "Which details matter?", Citations: []string{"a", "b"}, AnswerHint: "Review both details"}}, segments, "pod", "model", "practice-job")
	if err != nil || len(questions) != 1 {
		t.Fatalf("practice questions = %+v, err = %v", questions, err)
	}
	seedSnapshotTranscript(t, s, models.SourceEpisode, episode, "Unrelated new transcript")
	now := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	itemID, err := s.EnrollPracticeQuestionInReview(ctx, questions[0].ID, now)
	if err != nil || itemID == "" {
		t.Fatalf("review item = %q, err = %v", itemID, err)
	}
	again, err := s.EnrollPracticeQuestionInReview(ctx, questions[0].ID, now.Add(time.Hour))
	if err != nil || again != itemID {
		t.Fatalf("re-enrolled item = %q, err = %v", again, err)
	}
	schedules, err := s.ListReviewSchedules(ctx, "active", 0)
	if err != nil || len(schedules) != 1 || schedules[0].ItemID != itemID || schedules[0].Question != questions[0].Prompt {
		t.Fatalf("review schedules = %+v, err = %v", schedules, err)
	}
	var input string
	if err := s.DB.QueryRowContext(ctx, `SELECT b.input_json FROM learning_review_batches b JOIN learning_review_items i ON i.batch_id=b.id WHERE i.id=?`, itemID).Scan(&input); err != nil {
		t.Fatal(err)
	}
	var request provider.KnowledgeArticleRequest
	if err := json.Unmarshal([]byte(input), &request); err != nil || len(request.Materials) != 1 {
		t.Fatalf("review input = %+v, err = %v", request.Materials, err)
	}
	material := request.Materials[0]
	if material.ID != questions[0].ID || material.SnapshotID != snapshotID || material.Version != questions[0].TranscriptVersion || material.Content != "甲 乙" || !slices.Equal(material.Citations, []string{"a", "b"}) {
		t.Fatalf("frozen practice evidence = %+v", material)
	}
	if _, err := s.EnrollPracticeQuestionInReview(ctx, "", now); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("blank practice question: %v", err)
	}
	if _, err := s.EnrollPracticeQuestionInReview(ctx, "missing", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing practice question: %v", err)
	}
}
