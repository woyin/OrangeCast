package queue

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

type embeddingCheckpoint struct {
	Version          string                    `json:"version"`
	JobID            string                    `json:"job_id"`
	InputFingerprint string                    `json:"input_fingerprint"`
	Result           *provider.EmbeddingResult `json:"result"`
}

// ScheduleKnowledgeEmbeddings creates only locally frozen work for an already
// enabled exact connection. No supplier request is made by the scheduler.
func (w *Worker) ScheduleKnowledgeEmbeddings(ctx context.Context) error {
	p, err := w.selector.Embedding()
	if err != nil {
		return nil
	}
	configs, err := w.store.EnabledKnowledgeEmbeddingConfigs(ctx, p.Config())
	if err != nil {
		return err
	}
	for _, cfg := range configs {
		if _, _, err = w.store.ReserveKnowledgeEmbeddingBatch(ctx, cfg.ID); err != nil {
			return err
		}
	}
	return nil
}

func (w *Worker) doKnowledgeEmbedding(ctx context.Context, job *models.ProcessingJob) error {
	ex, err := w.store.GetJobExecution(ctx, job.ID)
	if err != nil {
		return err
	}
	var in store.KnowledgeEmbeddingJobInput
	if json.Unmarshal([]byte(ex.InputSnapshotJSON), &in) != nil || in.Version != store.KnowledgeEmbeddingJobVersion || ex.ConfigVersion != in.Version || (in.Kind != "content" && in.Kind != "preflight" && in.Kind != "query") || in.Config.ID != job.SourceID || in.Config.Provider != ex.ConfiguredProvider || in.Config.Model != ex.ConfiguredModel || in.Estimate == nil {
		return store.ErrInvalidEditorialState
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(ex.InputSnapshotJSON)))
	result, err := w.knowledgeEmbeddingResult(ctx, job, ex, in, fingerprint)
	if err != nil {
		return err
	}
	return w.commitKnowledgeEmbedding(ctx, job.ID, in, result)
}

func (w *Worker) knowledgeEmbeddingResult(ctx context.Context, job *models.ProcessingJob, ex *models.ProcessingJobExecution, in store.KnowledgeEmbeddingJobInput, fingerprint string) (*provider.EmbeddingResult, error) {
	if ex.CheckpointJSON != "" {
		return restoreEmbeddingCheckpoint(ex.CheckpointJSON, job.ID, in, fingerprint)
	}
	if ex.RemoteCallStarted {
		if err := w.store.SaveJobResult(ctx, job.ID, "", models.JobResultUnknown); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("embedding远端结果未知；没有自动再次调用，请核对供应商后明确重试")
	}
	result, err := w.callKnowledgeEmbedding(ctx, job, in)
	if err != nil {
		return nil, err
	}
	if err := w.saveEmbeddingCheckpoint(ctx, job, in, ex.InputSnapshotJSON, fingerprint, result); err != nil {
		return nil, err
	}
	return result, nil
}

func restoreEmbeddingCheckpoint(raw, jobID string, in store.KnowledgeEmbeddingJobInput, fingerprint string) (*provider.EmbeddingResult, error) {
	var cp embeddingCheckpoint
	if json.Unmarshal([]byte(raw), &cp) != nil || cp.Version != in.Version || cp.JobID != jobID || cp.InputFingerprint != fingerprint || cp.Result == nil || cp.Result.Model != in.Config.Model || len(cp.Result.Vectors) != len(in.Inputs()) || (in.Config.Dimensions != 0 && cp.Result.Dimensions != in.Config.Dimensions) {
		return nil, fmt.Errorf("embedding响应断点与冻结输入不一致；保留原记录，需明确恢复")
	}
	return cp.Result, nil
}

func (w *Worker) callKnowledgeEmbedding(ctx context.Context, job *models.ProcessingJob, in store.KnowledgeEmbeddingJobInput) (*provider.EmbeddingResult, error) {
	if err := w.store.CheckRunControl(ctx, job.ID); err != nil {
		return nil, err
	}
	p, err := w.selector.Embedding()
	if err != nil {
		return nil, err
	}
	original := p.Config()
	if original.Profile != in.Config.Profile || original.ConnectionID != in.Config.ConnectionID || original.Model != in.Config.Model || (original.Dimensions != 0 && original.Dimensions != in.Config.Dimensions) {
		return nil, fmt.Errorf("独立embedding连接或维度已变化，不能替换冻结端点")
	}
	if in.Config.Dimensions != 0 {
		p, err = p.WithDimensions(in.Config.Dimensions)
		if err != nil {
			return nil, err
		}
	}
	if _, err := w.store.HoldEmbeddingBudget(ctx, job.ID, in.Operation(), in.Config, in.Estimate); err != nil {
		return nil, err
	}
	if err = w.store.MarkKnowledgeEmbeddingCallStarted(ctx, job.ID, in); err != nil {
		return nil, err
	}
	var result *provider.EmbeddingResult
	if in.Kind == "query" {
		result, err = p.EmbedQuery(ctx, in.Inputs())
	} else {
		result, err = p.Embed(ctx, in.Inputs())
	}
	if err != nil {
		return nil, w.recordEmbeddingResponseError(ctx, job.ID, in, err)
	}
	return result, nil
}

func (w *Worker) recordEmbeddingResponseError(ctx context.Context, jobID string, in store.KnowledgeEmbeddingJobInput, err error) error {
	var responseErr *provider.EmbeddingResponseError
	if errors.As(err, &responseErr) {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		origin := embeddingOriginJobID(jobID, in)
		if receiptErr := w.store.RecordEmbeddingReceipt(saveCtx, origin, in, responseErr.Receipt); receiptErr != nil {
			return fmt.Errorf("embedding响应不可用且实际用量未持久化；不能自动重发")
		}
	}
	return err
}

func (w *Worker) saveEmbeddingCheckpoint(ctx context.Context, job *models.ProcessingJob, in store.KnowledgeEmbeddingJobInput, inputSnapshot, fingerprint string, result *provider.EmbeddingResult) error {
	cp := embeddingCheckpoint{Version: in.Version, JobID: job.ID, InputFingerprint: fingerprint, Result: result}
	raw, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := w.store.SaveKnowledgeEmbeddingCheckpoint(saveCtx, job.ID, inputSnapshot, string(raw)); err != nil {
		origin := embeddingOriginJobID(job.ID, in)
		if receiptErr := w.store.RecordEmbeddingReceipt(saveCtx, origin, in, result); receiptErr != nil {
			return fmt.Errorf("embedding响应与记账均未持久化；未知结果不能自动重发")
		}
		if current, e := w.store.GetJobExecution(saveCtx, job.ID); e == nil && current.InputSnapshotJSON == "{}" {
			_ = w.store.SaveJobResult(saveCtx, job.ID, `{"purged":true}`, models.JobResultComplete)
		}
		return fmt.Errorf("保存embedding响应失败，已保留实际用量；不能自动重发: %w", err)
	}
	return nil
}

func embeddingOriginJobID(jobID string, in store.KnowledgeEmbeddingJobInput) string {
	if in.OriginJobID == "" {
		return jobID
	}
	return in.OriginJobID
}

func (w *Worker) commitKnowledgeEmbedding(ctx context.Context, jobID string, in store.KnowledgeEmbeddingJobInput, result *provider.EmbeddingResult) error {
	if err := provider.ValidateEmbeddingResult(result, in.Config.Model, len(in.Inputs()), in.Config.Dimensions); err != nil {
		return err
	}
	origin := embeddingOriginJobID(jobID, in)
	if err := w.store.RecordEmbeddingReceipt(ctx, origin, in, result); err != nil {
		return fmt.Errorf("embedding已知响应记账失败: %w", err)
	}
	if origin != jobID {
		w.settleJobBudget(ctx, &models.ProcessingJob{ID: origin, JobType: models.JobKnowledgeEmbedding})
	}
	// Applicability and stop/pause checks occur after paid facts are durable.
	return w.store.CommitKnowledgeEmbeddingResponse(ctx, jobID, in, result)
}
