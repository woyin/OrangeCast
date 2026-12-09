package queue

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

// One stage retains one paid response identity. A durable response is restored
// before resolving any live connection, and never replayed through the supplier.
func (w *Worker) doQuestionStudy(ctx context.Context, job *models.ProcessingJob) (err error) {
	defer func() {
		if err != nil {
			_ = w.store.FailQuestionStudyGeneration(context.WithoutCancel(ctx), job.ID)
		}
	}()
	execution, err := w.store.GetJobExecution(ctx, job.ID)
	if err != nil {
		return err
	}
	in, err := loadQuestionStudyInput(job, execution)
	if err != nil {
		return err
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(execution.InputSnapshotJSON)))
	var checkpoint store.QuestionStudyCheckpoint
	if execution.CheckpointJSON != "" {
		if json.Unmarshal([]byte(execution.CheckpointJSON), &checkpoint) != nil || checkpoint.Version != in.Version || checkpoint.JobID != job.ID || checkpoint.InputHash != hash || checkpoint.Response == nil {
			return fmt.Errorf("问题对话断点与冻结输入不匹配，需要核对")
		}
	} else {
		response, err := w.callQuestionStudy(ctx, job, execution, in)
		if err != nil {
			return err
		}
		checkpoint = store.QuestionStudyCheckpoint{Version: in.Version, JobID: job.ID, InputHash: hash, Response: response}
		raw, err := json.Marshal(checkpoint)
		if err != nil {
			return err
		}
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err = w.saveQuestionStudyResponse(saveCtx, job, execution, in, response, string(raw)); err != nil {
			return err
		}
	}
	return w.finishQuestionStudy(ctx, job, in, checkpoint.Response)
}

func loadQuestionStudyInput(job *models.ProcessingJob, execution *models.ProcessingJobExecution) (store.QuestionStudyJobInput, error) {
	var in store.QuestionStudyJobInput
	if json.Unmarshal([]byte(execution.InputSnapshotJSON), &in) != nil || in.Version != store.QuestionStudyTaskVersion || execution.ConfigVersion != in.Version || (in.Stage != "generate" && in.Stage != "review") || in.Scope.Question == nil || in.Scope.Question.ID != job.SourceID || execution.ConfiguredProvider != in.Config.Provider || execution.ConfiguredModel != in.Model() || in.Estimate == nil {
		return in, store.ErrInvalidEditorialState
	}
	return in, validateQuestionStudyEstimate(in)
}

func validateQuestionStudyEstimate(in store.QuestionStudyJobInput) error {
	estimate, err := provider.EstimateQuestionStudy(in.Scope)
	if in.Stage == "review" {
		if in.Answer == nil {
			return store.ErrInvalidEditorialState
		}
		estimate, err = provider.EstimateQuestionStudyReview(in.Scope, *in.Answer)
	}
	if err != nil || estimate.InputFingerprint != in.Estimate.InputFingerprint || estimate.Method != in.Estimate.Method || estimate.InputTokens != in.Estimate.InputTokens || estimate.OutputTokens != in.Estimate.OutputTokens {
		return store.ErrInvalidEditorialState
	}
	return nil
}

func (w *Worker) callQuestionStudy(ctx context.Context, job *models.ProcessingJob, execution *models.ProcessingJobExecution, in store.QuestionStudyJobInput) (*provider.QuestionStudyResponse, error) {
	if execution.RemoteCallStarted {
		if err := w.store.SaveJobResult(ctx, job.ID, "", models.JobResultUnknown); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("问题对话远端结果未知，未自动再次调用；需明确核对")
	}
	client, err := w.selector.QuestionStudy(in.Config.GenerationModel, in.Config.ReviewModel)
	if err != nil {
		return nil, err
	}
	if client.Config() != in.Config {
		return nil, fmt.Errorf("问题对话连接已变化，不能替换冻结端点")
	}
	if _, err = w.store.HoldKnowledgeBudget(ctx, job.ID, in.Operation(), false, in.Config.Provider, in.Model(), in.Estimate); err != nil {
		return nil, err
	}
	if err = w.store.MarkQuestionStudyCallStarted(ctx, job.ID, in); err != nil {
		return nil, err
	}
	var response *provider.QuestionStudyResponse
	if in.Stage == "review" {
		response, err = client.Review(ctx, in.Scope, *in.Answer)
	} else {
		response, err = client.Generate(ctx, in.Scope)
	}
	return response, err
}

func (w *Worker) saveQuestionStudyResponse(ctx context.Context, job *models.ProcessingJob, execution *models.ProcessingJobExecution, in store.QuestionStudyJobInput, response *provider.QuestionStudyResponse, raw string) error {
	if err := w.store.SaveQuestionStudyCheckpoint(ctx, job.ID, execution.InputSnapshotJSON, raw); err != nil {
		origin := in.OriginJobID
		if origin == "" {
			origin = job.ID
		}
		if receiptErr := w.store.RecordQuestionStudyReceipt(ctx, origin, in, response); receiptErr != nil {
			return fmt.Errorf("问题对话响应及实际用量未持久化；未知结果不能自动重发")
		}
		return fmt.Errorf("问题对话响应保存失败，已保留实际用量；不能自动重发")
	}
	return nil
}

func (w *Worker) finishQuestionStudy(ctx context.Context, job *models.ProcessingJob, in store.QuestionStudyJobInput, response *provider.QuestionStudyResponse) error {
	origin := in.OriginJobID
	if origin == "" {
		origin = job.ID
	}
	if err := w.store.RecordQuestionStudyReceipt(ctx, origin, in, response); err != nil {
		return fmt.Errorf("问题对话已知响应记账失败: %w", err)
	}
	if origin != job.ID {
		w.settleJobBudget(ctx, &models.ProcessingJob{ID: origin, JobType: models.JobQuestionStudy})
	}
	if response.Failure != "" || response.UnverifiedModel || response.Model != in.Model() {
		return fmt.Errorf("问题对话响应不合格，已保留实际用量；未采用为回答")
	}
	if in.Stage == "review" {
		review, err := provider.ParseQuestionStudyReview(*in.Answer, response.Content)
		if err != nil {
			return err
		}
		return w.store.CommitQuestionStudyReview(ctx, job.ID, in, *review)
	}
	answer, err := provider.ParseQuestionStudyAnswer(in.Scope, response.Content)
	if err != nil {
		return err
	}
	return w.store.CommitQuestionStudyGeneration(ctx, job.ID, in, *answer)
}
