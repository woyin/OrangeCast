package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestQuestionStudyMessagesMaterialAndHistoryValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*QuestionStudyScope)
		want   string
	}{
		{"unknown source", func(s *QuestionStudyScope) { s.Materials[0].SourceType = "unknown" }, "invalid question study source"},
		{"material too large", func(s *QuestionStudyScope) { s.Materials[0].Content = strings.Repeat("x", 10*1024) }, "question study material capacity exceeded"},
		{"duplicate evidence", func(s *QuestionStudyScope) {
			m := &s.Materials[0]
			m.Segments = append(m.Segments, m.Segments[0])
		}, "invalid question study evidence"},
		{"corrupt accepted history", func(s *QuestionStudyScope) {
			s.History = []QuestionStudyHistoryItem{{Ordinal: 1, OwnerInput: "Earlier question", AcceptedJSON: `{"state":`}}
		}, "invalid accepted question study history"},
		{"mismatched owner understanding version", func(s *QuestionStudyScope) {
			s.Materials[0] = QuestionStudyMaterial{Key: "owner", Kind: "understanding", Revision: 2, Content: "My interpretation", Understanding: &KnowledgeMaterial{Kind: "understanding", Version: 1, Content: "My interpretation"}}
		}, "invalid Owner understanding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := studyScopeFixture()
			tc.change(&scope)
			scope.Materials[0].ContentHash = QuestionStudyMaterialHash(scope.Materials[0])
			messages, err := QuestionStudyMessages(scope)
			if messages != nil || err == nil || err.Error() != tc.want {
				t.Fatalf("QuestionStudyMessages = %v, %v; want nil, %q", messages, err, tc.want)
			}
			estimate, err := EstimateQuestionStudy(scope)
			if estimate != nil || err == nil || err.Error() != tc.want {
				t.Fatalf("EstimateQuestionStudy = %v, %v; want nil, %q", estimate, err, tc.want)
			}
		})
	}
}

func TestValidateQuestionStudyAnswerRejectsInvalidReviewInput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*QuestionStudyScope, *QuestionStudyAnswer)
		want   string
	}{
		{"missing scope", func(s *QuestionStudyScope, _ *QuestionStudyAnswer) { s.Question = nil }, "invalid question study scope"},
		{"unknown answer version", func(_ *QuestionStudyScope, a *QuestionStudyAnswer) { a.Version = "unknown" }, "invalid question study answer identity"},
		{"insufficient with claims", func(_ *QuestionStudyScope, a *QuestionStudyAnswer) { a.State, a.Reason = "insufficient", "No evidence" }, "invalid question study answer state"},
		{"source cited as personal understanding", func(s *QuestionStudyScope, a *QuestionStudyAnswer) {
			m := s.Materials[0]
			a.OwnerUnderstanding = []QuestionStudyOwnerReference{{MaterialKey: m.Key, Revision: m.Revision}}
		}, "invented Owner understanding"},
		{"blank claim", func(_ *QuestionStudyScope, a *QuestionStudyAnswer) { a.SourceClaims[0].Text = "  " }, "invalid question study claim"},
		{"reference without passage", func(_ *QuestionStudyScope, a *QuestionStudyAnswer) { a.SourceClaims[0].References[0].SegmentIDs = nil }, "missing actual question study segment"},
		{"aggregate answer too large", func(_ *QuestionStudyScope, a *QuestionStudyAnswer) {
			for i := 0; i < 9; i++ {
				a.AIExplanations = append(a.AIExplanations, QuestionStudyClaim{Text: strings.Repeat("x", 3900)})
			}
		}, "question study answer exceeds capacity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := studyScopeFixture()
			answer := studyAnswerFixture(scope)
			tc.change(&scope, &answer)
			err := ValidateQuestionStudyAnswer(scope, answer)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("ValidateQuestionStudyAnswer error = %v; want %q", err, tc.want)
			}
			messages, err := QuestionStudyReviewMessages(scope, answer)
			if messages != nil || err == nil || err.Error() != tc.want {
				t.Fatalf("QuestionStudyReviewMessages = %v, %v; want nil, %q", messages, err, tc.want)
			}
			estimate, err := EstimateQuestionStudyReview(scope, answer)
			if estimate != nil || err == nil || err.Error() != tc.want {
				t.Fatalf("EstimateQuestionStudyReview = %v, %v; want nil, %q", estimate, err, tc.want)
			}
		})
	}
}

func TestParseQuestionStudyReviewRejectsInvalidResponses(t *testing.T) {
	answer := studyAnswerFixture(studyScopeFixture())
	const valid = `{"version":"question-study-review-v1","verdict":"reject","reason":"Unsupported claim","checks":[]}`
	for _, tc := range []struct{ name, raw, want string }{
		{"response too large", valid + strings.Repeat(" ", 64*1024), "question study result exceeds capacity"},
		{"two JSON values", valid + ` {}`, "multiple question study JSON values"},
		{"blank reason", strings.Replace(valid, "Unsupported claim", " ", 1), "invalid question study review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			review, err := ParseQuestionStudyReview(answer, tc.raw)
			if review != nil || err == nil || err.Error() != tc.want {
				t.Fatalf("ParseQuestionStudyReview = %v, %v; want nil, %q", review, err, tc.want)
			}
		})
	}
}

func TestQuestionStudyGenerateRejectsUnusableHTTPResponses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"redirect refused", http.StatusTemporaryRedirect, "", "question study HTTP status 307; response body omitted"},
		{"response body too large", http.StatusOK, strings.Repeat(" ", 2*1024*1024+1), "question study response incomplete or exceeds capacity"},
		{"malformed response envelope", http.StatusOK, `{"choices":`, "invalid question study response envelope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/chat/completions" {
					t.Errorf("unexpected request path: %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Location", "/redirect-target")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(server.Close)
			client, err := NewSelector("", "").WithPod("test-key", server.URL, "study-model").QuestionStudy("", "")
			if err != nil {
				t.Fatal(err)
			}
			response, err := client.Generate(t.Context(), studyScopeFixture())
			if response != nil || err == nil || err.Error() != tc.want {
				t.Fatalf("Generate = %v, %v; want nil, %q", response, err, tc.want)
			}
		})
	}
}

func TestQuestionStudyClientRejectsInvalidInputBeforeTransport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected outbound request")
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	selector := NewSelector("", "").WithPod("test-key", server.URL, "study-model")
	client, err := selector.QuestionStudy("", "")
	if err != nil {
		t.Fatal(err)
	}
	scope := studyScopeFixture()
	for _, tc := range []struct {
		name string
		call func(*testing.T) (*QuestionStudyResponse, error)
		want error
	}{
		{"invalid generation scope", func(t *testing.T) (*QuestionStudyResponse, error) {
			return client.Generate(t.Context(), QuestionStudyScope{})
		}, errors.New("invalid question study scope")},
		{"invalid review answer", func(t *testing.T) (*QuestionStudyResponse, error) {
			return client.Review(t.Context(), scope, QuestionStudyAnswer{})
		}, errors.New("invalid question study answer identity")},
		{"canceled generation", func(t *testing.T) (*QuestionStudyResponse, error) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			response, err := client.Generate(ctx, scope)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Generate error = %v; want context.Canceled", err)
			}
			return response, err
		}, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, err := tc.call(t)
			if response != nil || err == nil || err.Error() != tc.want.Error() {
				t.Fatalf("client call = %v, %v; want nil, %q", response, err, tc.want)
			}
		})
	}
	invalid, err := selector.QuestionStudy("", "model\nname")
	if invalid != nil || err == nil || err.Error() != "question study model unavailable" {
		t.Fatalf("QuestionStudy = %v, %v; want nil and invalid model error", invalid, err)
	}
}

func TestKnowledgeArticleStepRejectsInvalidRequestBeforeTransport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected outbound article request")
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	provider := NewOpenAIProvider("test-key").WithBaseURL(server.URL)
	for _, tc := range []struct {
		name string
		req  KnowledgeArticleRequest
		want string
	}{
		{"unknown prompt version", KnowledgeArticleRequest{PromptVersion: "unknown"}, "未知文章提示版本"},
		{"output limit below minimum", KnowledgeArticleRequest{Stage: "discover", PromptVersion: KnowledgeArticlePromptVersion, StageConfigs: map[string]KnowledgeStageConfig{"discover": {Model: "test-model", MaxOutputTokens: 255}}}, "阶段模型或输出上限无效: discover"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, usage, err := provider.KnowledgeArticleStep(t.Context(), tc.req)
			if result != nil || usage != (TaskUsage{}) || err == nil || err.Error() != tc.want {
				t.Fatalf("KnowledgeArticleStep = %v, %+v, %v; want nil, zero usage, %q", result, usage, err, tc.want)
			}
		})
	}
}
