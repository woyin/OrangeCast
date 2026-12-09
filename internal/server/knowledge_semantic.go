package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/woyin/orangecast/internal/provider"
	"io"
	"net/http"
	"strings"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/store"
)

type knowledgeSemanticCommand struct {
	Action           string `json:"action"`
	Query            string `json:"query"`
	ConfigID         string `json:"config_id"`
	RequestKey       string `json:"request_key"`
	JobID            string `json:"job_id"`
	ExpectedRevision int    `json:"expected_revision"`
	AllowUnknown     bool   `json:"allow_unknown"`
}
type knowledgeSemanticJobState struct {
	JobID           string `json:"job_id"`
	Status          string `json:"status"`
	ResultState     string `json:"result_state"`
	Error           string `json:"error"`
	QueryReady      bool   `json:"query_ready"`
	KnownResponse   bool   `json:"known_response"`
	RemoteStarted   bool   `json:"remote_started"`
	ControlRevision int    `json:"control_revision"`
}

func (srv *Server) currentKnowledgeEmbeddingConfig(ctx context.Context, id string) (*store.KnowledgeEmbeddingConfig, error) {
	client, err := srv.selector.Embedding()
	if err != nil {
		return nil, err
	}
	route := client.Config()
	if id == "" {
		configs, err := srv.store.EnabledKnowledgeEmbeddingConfigs(ctx, route)
		if err != nil {
			return nil, err
		}
		if len(configs) != 1 {
			return nil, store.ErrNotFound
		}
		return configs[0], nil
	}
	cfg, err := srv.store.GetKnowledgeEmbeddingConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	if cfg.Profile != route.Profile || cfg.ConnectionID != route.ConnectionID || cfg.Model != route.Model || (route.Dimensions != 0 && route.Dimensions != cfg.Dimensions) {
		return nil, store.ErrConflict
	}
	return cfg, nil
}

func (srv *Server) handleKnowledgeSemantic(w http.ResponseWriter, r *http.Request) {
	var job *models.ProcessingJob
	var err error
	switch r.Method {
	case http.MethodGet:
		job, err = srv.findKnowledgeSemanticJob(r)
	case http.MethodPost:
		var ok bool
		job, err, ok = srv.reserveKnowledgeSemanticJob(w, r)
		if !ok {
			return
		}
	default:
		w.WriteHeader(405)
		return
	}
	if err != nil {
		semanticHTTPError(w, err)
		return
	}
	srv.writeKnowledgeSemanticJobState(w, r, job)
}

func (srv *Server) findKnowledgeSemanticJob(r *http.Request) (*models.ProcessingJob, error) {
	q := r.URL.Query()
	if key := q.Get("request_key"); key != "" {
		return srv.findKnowledgeSemanticJobByRequest(r.Context(), key, q.Get("request_action"))
	}
	if id := q.Get("job_id"); id != "" {
		return srv.store.GetJob(r.Context(), id)
	}
	return srv.store.FindKnowledgeQueryEmbeddingJob(r.Context(), q.Get("config_id"), q.Get("query"))
}

func (srv *Server) findKnowledgeSemanticJobByRequest(ctx context.Context, key, action string) (*models.ProcessingJob, error) {
	if _, err := uuid.Parse(key); err != nil {
		return nil, store.ErrInvalidEditorialState
	}
	var jobID sql.NullString
	var err error
	switch action {
	case "query":
		err = srv.store.DB.QueryRowContext(ctx, `SELECT job_id FROM knowledge_query_requests WHERE request_key=?`, key).Scan(&jobID)
	case "preflight", "retry":
		err = srv.store.DB.QueryRowContext(ctx, `SELECT job_id FROM knowledge_embedding_requests WHERE request_key=?`, action+":"+key).Scan(&jobID)
	default:
		return nil, store.ErrInvalidEditorialState
	}
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !jobID.Valid) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return srv.store.GetJob(ctx, jobID.String)
}

func (srv *Server) reserveKnowledgeSemanticJob(w http.ResponseWriter, r *http.Request) (*models.ProcessingJob, error, bool) {
	var command knowledgeSemanticCommand
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&command) != nil {
		http.Error(w, "语义搜索请求无效或超过容量", 400)
		return nil, nil, false
	}
	var tail any
	if decoder.Decode(&tail) != io.EOF {
		http.Error(w, "只允许一个语义搜索命令", 400)
		return nil, nil, false
	}
	switch command.Action {
	case "preflight":
		client, err := srv.selector.Embedding()
		if err != nil {
			return nil, err, true
		}
		job, _, err := srv.store.ReserveKnowledgeEmbeddingPreflight(r.Context(), command.RequestKey, client.Config())
		return job, err, true
	case "query", "evaluation_query":
		return srv.reserveKnowledgeSemanticQuery(w, r.Context(), command)
	case "retry":
		job, _, err := srv.store.RetryKnowledgeEmbeddingJob(r.Context(), command.JobID, command.RequestKey, command.ExpectedRevision, command.AllowUnknown)
		return job, err, true
	default:
		http.Error(w, "未知语义搜索操作", 400)
		return nil, nil, false
	}
}

func (srv *Server) reserveKnowledgeSemanticQuery(w http.ResponseWriter, ctx context.Context, command knowledgeSemanticCommand) (*models.ProcessingJob, error, bool) {
	cfg, e := srv.currentKnowledgeEmbeddingConfig(ctx, command.ConfigID)
	if e != nil {
		semanticHTTPError(w, e)
		return nil, nil, false
	}
	if command.Action == "evaluation_query" && command.ExpectedRevision < 1 {
		semanticHTTPError(w, store.ErrInvalidEditorialState)
		return nil, nil, false
	}
	if command.Action == "query" {
		_, reason, e := srv.store.KnowledgeEmbeddingQualityGate(ctx, cfg.ID)
		if e != nil {
			semanticHTTPError(w, e)
			return nil, nil, false
		}
		if !cfg.SemanticEnabled || reason != "" {
			http.Error(w, "语义检索尚未通过有效质量准入并开启；请继续使用FTS。", 409)
			return nil, nil, false
		}
	}
	if command.ExpectedRevision > 0 && command.ExpectedRevision != cfg.Revision {
		semanticHTTPError(w, store.ErrConflict)
		return nil, nil, false
	}
	job, _, err := srv.store.ReserveKnowledgeQueryEmbeddingRequest(ctx, cfg.ID, command.Query, command.RequestKey)
	return job, err, true
}

func (srv *Server) writeKnowledgeSemanticJobState(w http.ResponseWriter, r *http.Request, job *models.ProcessingJob) {
	if job == nil || job.JobType != models.JobKnowledgeEmbedding {
		http.NotFound(w, r)
		return
	}
	execution, err := srv.store.GetJobExecution(r.Context(), job.ID)
	if err != nil {
		semanticHTTPError(w, err)
		return
	}
	state := knowledgeSemanticJobState{JobID: job.ID, Status: string(job.Status), ResultState: execution.ResultState, Error: runPublicError(automationError(job.LastError)), KnownResponse: execution.CheckpointJSON != "", RemoteStarted: execution.RemoteCallStarted}
	if err = srv.store.DB.QueryRowContext(r.Context(), `SELECT control_revision FROM processing_jobs WHERE id=?`, job.ID).Scan(&state.ControlRevision); err != nil {
		http.Error(w, "读取任务状态失败", 500)
		return
	}
	var in store.KnowledgeEmbeddingJobInput
	if json.Unmarshal([]byte(execution.InputSnapshotJSON), &in) == nil && in.Kind == "query" {
		if _, e := srv.currentKnowledgeEmbeddingConfig(r.Context(), in.Config.ID); e == nil {
			_, e = srv.store.KnowledgeQueryEmbedding(r.Context(), in.Config.ID, in.Query)
			state.QueryReady = e == nil
			if e != nil && !errors.Is(e, store.ErrNotFound) && state.Error == "" {
				state.Error = "语义缓存已失效；本次继续使用FTS。"
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(state)
}

func semanticHTTPError(w http.ResponseWriter, err error) {
	code := 400
	message := "语义操作未完成，请核对搜索设置与任务记录。"
	switch {
	case errors.Is(err, store.ErrConflict):
		code = 409
		message = "配置、来源范围或请求身份已变化；请核对后重新操作，原查询保留。"
	case errors.Is(err, store.ErrNotFound):
		code = 404
		message = "语义任务、配置或缓存不存在。"
	case errors.Is(err, provider.ErrEmbeddingUnavailable):
		message = "独立语义连接尚未配置，本次可继续使用FTS。"
	case errors.Is(err, store.ErrInvalidEditorialState):
		message = strings.TrimPrefix(runPublicError(err.Error()), store.ErrInvalidEditorialState.Error()+": ")
	}
	http.Error(w, message, code)
}
