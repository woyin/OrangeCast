package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/woyin/orangecast/internal/auth"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

func TestDigestRewriteRetryQueuesOnlyOneChannelJob(t *testing.T) {
	srv, cookie, _, episodeID := seedDigestEpisode(t)
	ctx := t.Context()
	digest, err := srv.store.CreateEpisodeDigest(ctx, &models.EpisodeDigest{
		SourceType: models.SourceEpisode, SourceID: episodeID, Title: "Original digest", Provider: "fake", Model: "m", PromptVersion: "v1",
	}, []models.DigestBlock{{Type: models.DigestBlockParaphrase, Text: "Original paragraph", Citations: []string{"seg-0001"}}})
	if err != nil {
		t.Fatal(err)
	}
	const path = "/digest/rewrite-retry"
	if w := doWithCookie(srv, cookie, http.MethodGet, path); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d %s", w.Code, w.Body)
	}
	for _, tc := range []struct {
		name, id string
		status   int
	}{
		{"unknown digest", "missing", http.StatusConflict},
		{"first retry", digest.ID, http.StatusSeeOther},
		{"duplicate retry", digest.ID, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := postForm(t, srv, cookie, path, url.Values{"digest_id": {tc.id}}.Encode())
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.status, w.Body)
			}
			if tc.status == http.StatusSeeOther && w.Header().Get("Location") != "/digest/"+digest.ID {
				t.Fatalf("redirect = %q", w.Header().Get("Location"))
			}
		})
	}
	jobs, err := srv.store.ListQueuedOrRunning(ctx)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("active jobs = %+v, err = %v", jobs, err)
	}
	if job := jobs[0]; job.JobType != models.JobDigestRewrite || job.SourceID != episodeID {
		t.Fatalf("unexpected job: %+v", job)
	}
	execution, err := srv.store.GetJobExecution(ctx, jobs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var input map[string]string
	if err := json.Unmarshal([]byte(execution.InputSnapshotJSON), &input); err != nil {
		t.Fatal(err)
	}
	if input["digest_id"] != digest.ID || input["digest_version"] != strconv.Itoa(digest.Version) || input["channel"] != string(models.DigestChannelXiaohongshu) {
		t.Fatalf("rewrite input = %v", input)
	}
}

// Build a single-page PDF with byte offsets computed from the fixture itself.
func qualityDocumentPDF(textCommands string) string {
	objects := []string{
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 >>`,
		`<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>`,
		`<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>`,
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(textCommands), textCommands),
	}
	var content strings.Builder
	content.WriteString("%PDF-1.4\n")
	offsets := make([]int, 0, len(objects))
	for i, object := range objects {
		offsets = append(offsets, content.Len())
		fmt.Fprintf(&content, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	xref := content.Len()
	fmt.Fprintf(&content, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&content, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&content, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return content.String()
}

func TestDocumentPDFValidationAndPersistence(t *testing.T) {
	srv := newTestServer(t)
	const path = "/documents/pdf"
	for _, tc := range []struct {
		name, method, file, data, title string
		status                          int
		message                         string
	}{
		{"wrong method", http.MethodGet, "", "", "", http.StatusMethodNotAllowed, "方法不允许"},
		{"missing file", http.MethodPost, "", "", "", http.StatusBadRequest, "请选择"},
		{"too large", http.MethodPost, "large.pdf", strings.Repeat("x", maxDocumentSize+1), "", http.StatusRequestEntityTooLarge, "超过 4MB"},
		{"invalid format", http.MethodPost, "invalid.pdf", "plain text", "", http.StatusBadRequest, "PDF 格式无效"},
		{"empty title and filename stem", http.MethodPost, ".pdf", qualityDocumentPDF("BT /F1 12 Tf 10 100 Td (Evidence text) Tj ET"), "", http.StatusBadRequest, "保存 PDF 证据失败"},
		{"filename title", http.MethodPost, "evidence.pdf", qualityDocumentPDF("BT /F1 12 Tf 10 100 Td (Evidence text) Tj ET"), "", http.StatusSeeOther, "evidence"},
		{"explicit title", http.MethodPost, "evidence.pdf", qualityDocumentPDF("BT /F1 12 Tf 10 100 Td (Evidence text) Tj ET"), "  Selected title  ", http.StatusSeeOther, "Selected title"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			if tc.file != "" {
				part, err := form.CreateFormFile("pdf", tc.file)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := part.Write([]byte(tc.data)); err != nil {
					t.Fatal(err)
				}
			}
			if err := form.WriteField("title", tc.title); err != nil {
				t.Fatal(err)
			}
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(tc.method, path, &body)
			r.Header.Set("Content-Type", form.FormDataContentType())
			w := httptest.NewRecorder()
			srv.handleDocumentPDF(w, r)
			if r.MultipartForm != nil {
				t.Cleanup(func() {
					if err := r.MultipartForm.RemoveAll(); err != nil {
						t.Error(err)
					}
				})
			}
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.status, w.Body)
			}
			if tc.status != http.StatusSeeOther {
				if !strings.Contains(w.Body.String(), tc.message) {
					t.Fatalf("body = %q, want %q", w.Body, tc.message)
				}
				return
			}
			id, ok := strings.CutPrefix(w.Header().Get("Location"), "/documents/")
			if !ok || id == "" {
				t.Fatalf("unexpected redirect: %q", w.Header().Get("Location"))
			}
			doc, err := srv.store.GetDocument(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if doc.Title != tc.message || doc.OriginKind != "pdf" || doc.OriginURL != tc.file || doc.Content != "Evidence text" {
				t.Fatalf("stored PDF = %+v", doc)
			}
		})
	}
	docs, err := srv.store.ListDocuments(t.Context())
	if err != nil || len(docs) != 2 {
		t.Fatalf("persisted documents = %+v, err = %v", docs, err)
	}
}

func TestEvidenceGapCandidateLookupAndExcerptQueue(t *testing.T) {
	srv, _, _, episodeID := seedDigestEpisode(t)
	ctx := t.Context()
	if err := srv.store.UpsertEvidenceAudio(ctx, models.SourceEpisode, episodeID, "original.mp3", "mp3", 8, "original-audio-sha"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := srv.store.FreezeSourceSnapshot(ctx, models.SourceEpisode, episodeID)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.RebuildKnowledgeSearch(ctx); err != nil {
		t.Fatal(err)
	}
	question, err := srv.store.CreateLearningQuestion(ctx, store.LearningQuestion{Body: "Where is the first point?"})
	if err != nil {
		t.Fatal(err)
	}
	gap, err := srv.store.CreateEvidenceGap(ctx, "question", question.ID, question.Revision, "practice", "owner", "要点一", "")
	if err != nil {
		t.Fatal(err)
	}
	path := "/questions/" + question.ID + "/gaps"
	get := func(id string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		srv.handleEvidenceGaps(w, httptest.NewRequest(http.MethodGet, path+"?"+url.Values{"gap": {id}, "q": {"要点一"}}.Encode(), nil))
		return w
	}
	if w := get("unknown"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown gap: %d %s", w.Code, w.Body)
	}
	if w := get(gap.ID); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "要点一") || !strings.Contains(w.Body.String(), "/evidence/"+snapshot.ID) {
		t.Fatalf("candidate page: %d %s", w.Code, w.Body)
	}
	result, err := srv.store.FindEvidenceGapCandidates(ctx, "question", question.ID, gap.ID, "要点一", false, "")
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(result.Candidates, func(c store.EvidenceGapCandidate) bool {
		return c.SnapshotID == snapshot.ID && c.SegmentID == "seg-0001" && c.Playable
	})
	if index < 0 {
		t.Fatalf("no playable frozen candidate: %+v", result)
	}
	candidate := result.Candidates[index]
	queue, err := srv.store.GetListeningQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, gapID, revision, queueRevision, method, key string
		status                                            int
	}{
		{"stale question", gap.ID, "0", "invalid", result.Method, candidate.Key, http.StatusConflict},
		{"invalid queue revision", gap.ID, "1", "invalid", result.Method, candidate.Key, http.StatusBadRequest},
		{"unknown gap", "missing", "1", strconv.FormatInt(queue.Revision, 10), result.Method, candidate.Key, http.StatusBadRequest},
		{"retrieval method changed", gap.ID, "1", strconv.FormatInt(queue.Revision, 10), "hybrid", candidate.Key, http.StatusConflict},
		{"unknown candidate", gap.ID, "1", strconv.FormatInt(queue.Revision, 10), result.Method, "missing", http.StatusBadRequest},
		{"queue playable excerpt", gap.ID, "1", strconv.FormatInt(queue.Revision, 10), result.Method, candidate.Key, http.StatusSeeOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := qualityFormRequest(path, url.Values{"action": {"excerpt"}, "gap_id": {tc.gapID}, "expected_revision": {tc.revision}, "queue_revision": {tc.queueRevision}, "retrieval_method": {tc.method}, "candidate_key": {tc.key}, "query": {"要点一"}})
			w := httptest.NewRecorder()
			srv.handleEvidenceGaps(w, r)
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.status, w.Body)
			}
			after, err := srv.store.GetListeningQueue(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tc.status == http.StatusSeeOther {
				if len(after.Items) != 1 || after.Items[0].SourceID != episodeID || after.Items[0].Mode != "excerpt" || after.Items[0].ExcerptID == "" || after.Revision != queue.Revision+1 {
					t.Fatalf("queued excerpt = %+v", after)
				}
			} else if len(after.Items) != 0 || after.Revision != queue.Revision {
				t.Fatalf("rejected request changed queue: %+v", after)
			}
		})
	}
	if _, err := srv.store.ChangeLearningQuestion(ctx, question.ID, question.Revision, store.LearningQuestionChange{Action: "edit", Body: "Updated question"}); err != nil {
		t.Fatal(err)
	}
	if w := get(gap.ID); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "原缺口的判断已过期") {
		t.Fatalf("expired gap: %d %s", w.Code, w.Body)
	}
}

func qualityFormRequest(path string, form url.Values) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func TestCuratorRequestAndFallbackEnforceSourcePolicy(t *testing.T) {
	srv, _, _, episodeID := seedDigestEpisode(t)
	ctx := t.Context()
	kp, err := srv.store.CreateManualKeyPoint(ctx, store.KeyPointRow{SourceType: models.SourceEpisode, SourceID: episodeID, SourceTitle: "Episode", Content: "First point", Description: "Explanation", CitationsJSON: `["seg-0001"]`, TimeEnd: 10})
	if err != nil {
		t.Fatal(err)
	}
	proposal := &models.ArticleProposal{Title: "Title", Thesis: "Thesis", Audience: "Audience"}
	authorization := &curatorAuthorization{proposal: proposal, profile: &models.EditorialProfile{Voice: "Direct"}}
	checkRequestError := func(want string) {
		t.Helper()
		req, err := srv.curatorRequest(ctx, authorization, "external")
		if err == nil || err.Error() != want || len(req.Materials) != 0 {
			t.Fatalf("curator request = %+v, err = %v, want %q", req, err, want)
		}
	}
	proposal.CandidateKeyPoints = `[]`
	checkRequestError("提案没有候选材料")
	proposal.CandidateKeyPoints = `["missing"]`
	checkRequestError("候选材料不存在")
	if err := srv.validateEditorialMaterialsProvider(ctx, []provider.ArticleMaterial{{KeyPointID: "missing"}}, "external"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing material: %v", err)
	}
	proposal.CandidateKeyPoints = fmt.Sprintf(`[%q]`, kp.ID)
	if err := srv.store.SetSourceProductionPolicy(ctx, models.SourceEpisode, episodeID, "internal", models.ModelDataLocalOnly); err != nil {
		t.Fatal(err)
	}
	checkRequestError("候选材料不可发送给 Curator")
	if err := srv.validateEditorialMaterialsProvider(ctx, []provider.ArticleMaterial{{KeyPointID: kp.ID}}, "external"); err == nil || err.Error() != "备用 Provider 不符合素材 ModelDataPolicy" {
		t.Fatalf("fallback provider policy error = %v", err)
	}
	if err := srv.store.SetSourceProductionPolicy(ctx, models.SourceEpisode, episodeID, "internal", models.ModelDataExternalAllowed); err != nil {
		t.Fatal(err)
	}
	req, err := srv.curatorRequest(ctx, authorization, "external")
	if err != nil {
		t.Fatal(err)
	}
	if req.Title != proposal.Title || req.Thesis != proposal.Thesis || req.Audience != proposal.Audience || req.Voice != authorization.profile.Voice || len(req.Materials) != 1 {
		t.Fatalf("unexpected curator request: %+v", req)
	}
	if m := req.Materials[0]; m.KeyPointID != kp.ID || m.SourceID != episodeID || m.SourceTitle != kp.SourceTitle || m.Content != kp.Content || m.Description != kp.Description || !slices.Equal(m.Citations, []string{"seg-0001"}) {
		t.Fatalf("unexpected material: %+v", m)
	}
	if err := srv.validateEditorialMaterialsProvider(ctx, req.Materials, "external"); err != nil {
		t.Fatalf("approved fallback provider: %v", err)
	}
}

func TestCleanupLoginLimiterPreservesActiveLimit(t *testing.T) {
	srv := &Server{loginLimiter: auth.NewRateLimiter(1, time.Hour)}
	if !srv.loginLimiter.Allow("client-a") {
		t.Fatal("initial attempt was blocked")
	}
	srv.CleanupLoginLimiter()
	if srv.loginLimiter.Allow("client-a") {
		t.Fatal("cleanup reset the active window")
	}
	if !srv.loginLimiter.Allow("client-b") {
		t.Fatal("another client inherited the active window")
	}
}

func TestCalStatusLabel(t *testing.T) {
	for status, want := range map[string]string{"proposed": "待采用", "adopted": "已采用", "dismissed": "已丢弃", "custom": "custom"} {
		if got := calStatusLabel(status); got != want {
			t.Errorf("calStatusLabel(%q) = %q, want %q", status, got, want)
		}
	}
}

func TestGzipResponseWriterUnwrap(t *testing.T) {
	original := httptest.NewRecorder()
	wrapped := &gzipResponseWriter{ResponseWriter: original}
	if got := wrapped.Unwrap(); got != original {
		t.Fatalf("Unwrap() = %T, want original recorder", got)
	}
}

func TestExportAndPublicationErrorMessages(t *testing.T) {
	var exported error = &exportError{Msg: "source export unavailable"}
	if got := exported.Error(); got != "source export unavailable" {
		t.Fatalf("export error = %q", got)
	}
	cause := errors.New("publication database unavailable")
	var wrapped error = publicationDBError{err: cause}
	if wrapped.Error() != cause.Error() || !errors.Is(wrapped, cause) {
		t.Fatalf("publication error = %v, cause = %v", wrapped, errors.Unwrap(wrapped))
	}
}

func TestUploadFilePath(t *testing.T) {
	tempDir := t.TempDir()
	if got, want := uploadFilePath(tempDir, "upload-123"), filepath.Join(tempDir, "uploads", "upload-123"); got != want {
		t.Fatalf("upload path = %q, want %q", got, want)
	}
}

func TestXiaoyuzhouPodcastID(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"https://www.xiaoyuzhoufm.com/podcast/abc123?ref=search", "abc123"},
		{"https://www.xiaoyuzhoufm.com/episode/abc123", ""},
		{"https://www.xiaoyuzhoufm.com/podcast/", ""},
	} {
		if got, ok := xiaoyuzhouPodcastID(tc.raw); got != tc.want || ok != (tc.want != "") {
			t.Errorf("xiaoyuzhouPodcastID(%q) = %q, %t; want %q", tc.raw, got, ok, tc.want)
		}
	}
}

func TestQuestionStudyRejectsInvalidCommandsWithoutQueuing(t *testing.T) {
	srv := newTestServer(t)
	ctx := t.Context()
	question, err := srv.store.CreateLearningQuestion(ctx, store.LearningQuestion{Body: "Keep this study scope"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := srv.store.StartQuestionStudySession(ctx, question.ID, "95ea75a0-7219-4b85-9655-e0a507918a83")
	if err != nil {
		t.Fatal(err)
	}
	path := "/questions/" + question.ID + "/study"
	for _, tc := range []struct {
		name, body, message string
		status              int
	}{
		{"malformed form", "action=%", "表单无效", http.StatusBadRequest},
		{"invalid start key", "action=start&request_key=invalid", store.ErrInvalidEditorialState.Error(), http.StatusBadRequest},
		{"non-numeric revision", url.Values{"action": {"ask"}, "session_id": {session.ID}, "expected_revision": {"first"}}.Encode(), store.ErrInvalidEditorialState.Error(), http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Accept", "application/json")
			w := httptest.NewRecorder()
			srv.handleQuestionStudy(w, r)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.message) {
				t.Fatalf("response = %d %q, want %d with %q", w.Code, w.Body, tc.status, tc.message)
			}
		})
	}
	sessions, err := srv.store.ListQuestionStudySessions(ctx, question.ID)
	if err != nil || len(sessions) != 1 || sessions[0].ID != session.ID || sessions[0].Revision != session.Revision {
		t.Fatalf("sessions = %+v, err = %v", sessions, err)
	}
	jobs, err := srv.store.ListQueuedOrRunning(ctx)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("active jobs = %+v, err = %v", jobs, err)
	}
}

func TestParseKnowledgeDraftBlocksRetainsPurposeAcrossEdits(t *testing.T) {
	const previous = `[{"id":"intro","purpose_section":"opening"},{"id":"example","purpose_section":"application"}]`
	form := url.Values{"block_text": {"Edited example", "Legacy block"}, "block_id_0": {"example"}, "block_kind_0": {"body"}, "block_material_0": {"material-a", "material-b"}, "block_material_1": {"material-a"}, "block_quotes_0": {"[]"}}
	blocks, used, err := parseKnowledgeDraftBlocks(qualityFormRequest("/knowledge-articles/action", form), previous)
	if err != nil || len(blocks) != 2 {
		t.Fatalf("blocks = %+v, err = %v", blocks, err)
	}
	if blocks[0].ID != "example" || blocks[0].PurposeSection != "application" || blocks[0].Text != "Edited example" || blocks[0].Kind != "body" || !slices.Equal(blocks[0].MaterialIDs, []string{"material-a", "material-b"}) {
		t.Fatalf("identified block = %+v", blocks[0])
	}
	if blocks[1].ID != "" || blocks[1].PurposeSection != "application" || blocks[1].Text != "Legacy block" || !slices.Equal(blocks[1].MaterialIDs, []string{"material-a"}) {
		t.Fatalf("legacy block = %+v", blocks[1])
	}
	if len(used) != 2 || !used["material-a"] || !used["material-b"] {
		t.Fatalf("used materials = %v", used)
	}
	form.Set("block_quotes_0", "[")
	if blocks, used, err := parseKnowledgeDraftBlocks(qualityFormRequest("/knowledge-articles/action", form), previous); !errors.Is(err, store.ErrInvalidEditorialState) || blocks != nil || used != nil {
		t.Fatalf("invalid quote returned blocks=%+v materials=%v err=%v", blocks, used, err)
	}
}

func TestParsePodcastPageKeepsFirstMetadataAndFindsLinkedShow(t *testing.T) {
	info := parsePageInfo(`<head>
 <meta name="og:title" content=" Show &amp; Title ">
 <meta property="og:title" content="Later title">
 <meta name="og:image" content="https://images.example.com/first.jpg">
 <meta property="og:image" content="https://images.example.com/second.jpg">
 <meta property="og:site_name" content="Show Network">
 <link rel="alternate" type="application/rss+xml">
 <link rel="alternate" type="application/rss+xml" href="/feed.xml">
 <script id="__NEXT_DATA__">{invalid json}</script>
 </head><body><a>About</a><a href="https://www.xiaoyuzhoufm.com/podcast/show123">Show</a></body>`)
	if info.Title != "Show & Title" || info.ImageURL != "https://images.example.com/first.jpg" || info.Author != "Show Network" || info.XiaoyuzhouID != "show123" || !slices.Equal(info.RSSHrefs, []string{"/feed.xml"}) {
		t.Fatalf("podcast page metadata = %+v", info)
	}
}
