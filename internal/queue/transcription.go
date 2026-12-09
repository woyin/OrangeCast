package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/woyin/orangecast/internal/filehash"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

// transcriptionCheckpoint explicitly includes fields omitted by TranscriptResult's
// artifact JSON. Input/configuration identity and paid-call identity survive restart.
type transcriptionCheckpoint struct {
	OriginJobID        string                     `json:"origin_job_id,omitempty"`
	JobID              string                     `json:"job_id"`
	AudioSHA256        string                     `json:"audio_sha256"`
	ConfiguredProvider string                     `json:"configured_provider"`
	ConfiguredModel    string                     `json:"configured_model"`
	Provider           string                     `json:"provider"`
	Model              string                     `json:"model"`
	Result             *provider.TranscriptResult `json:"result"`
	Usage              provider.TaskUsage         `json:"usage"`
	// Chunks 是分块转录的断点：每块完成后立即落盘，恢复时只补未完成的块。
	// 已计费块不得遗失，也不得自动重发。
	Chunks []asrChunkCheckpoint `json:"chunks,omitempty"`
	// Pending 标记"已发起但结果未知"的块：崩溃或取消后该块可能已计费，
	// 恢复时不得自动重发，必须由 Owner 显式重试。
	Pending *asrChunkPending `json:"pending,omitempty"`
}

// asrChunkPending 已发起但结果未知的分块。
type asrChunkPending struct {
	Index         int     `json:"index"`
	OffsetSeconds float64 `json:"offset_seconds"`
}

// asrChunkCheckpoint 一个已完成 ASR 分块的响应与计量。
type asrChunkCheckpoint struct {
	Index         int                        `json:"index"`
	OffsetSeconds float64                    `json:"offset_seconds"`
	Result        *provider.TranscriptResult `json:"result"`
	Usage         provider.TaskUsage         `json:"usage"`
}

// transcribeDurably is shared by source ingestion and personal voice drafts.
// No known response is replayed; a started call without a usable checkpoint is unknown.
func (w *Worker) transcribeDurably(ctx context.Context, job *models.ProcessingJob, p provider.TranscriptionProvider, path string, frozenHashes ...string) (*transcriptionCheckpoint, error) {
	exec, err := w.store.GetJobExecution(ctx, job.ID)
	if err != nil {
		return nil, err
	}
	cp, hash, err := loadTranscriptionCheckpoint(job, exec, path, frozenHashes)
	if err != nil {
		return nil, err
	}
	if cp.Pending != nil || (exec.CheckpointJSON == "" && exec.RemoteCallStarted) {
		if err := w.store.SaveJobResult(ctx, job.ID, "", models.JobResultUnknown); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("转录远端结果未知，请显式重试；自动恢复未再次调用供应商")
	}
	if cp.Result == nil {
		cp, err = w.requestTranscription(ctx, job, p, exec, path, hash, cp.OriginJobID)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(cp)
		if err != nil {
			return nil, err
		}
		// Preserve the response even when shutdown canceled the request context just
		// after the supplier returned. This bounded write cannot start another call.
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := w.store.SaveJobCheckpoint(saveCtx, job.ID, string(raw)); err != nil {
			return nil, fmt.Errorf("持久化转录响应: %w", err)
		}
	}
	if err := w.recordTranscriptionUsage(ctx, job.ID, exec.InputSnapshotJSON, cp); err != nil {
		return nil, err
	}
	cp.Result.Model, cp.Result.Usage = cp.Model, cp.Usage
	return &cp, nil
}

func loadTranscriptionCheckpoint(job *models.ProcessingJob, exec *models.ProcessingJobExecution, path string, frozenHashes []string) (transcriptionCheckpoint, string, error) {
	hash := ""
	var err error
	if exec.CheckpointJSON != "" && len(frozenHashes) == 1 {
		hash = frozenHashes[0]
	} else {
		hash, err = filehash.SHA256(path)
		if err != nil {
			return transcriptionCheckpoint{}, "", err
		}
		if len(frozenHashes) == 1 && frozenHashes[0] != hash {
			return transcriptionCheckpoint{}, "", fmt.Errorf("录音指纹不符")
		}
	}
	var cp transcriptionCheckpoint
	if exec.CheckpointJSON != "" {
		if err := json.Unmarshal([]byte(exec.CheckpointJSON), &cp); err != nil || cp.JobID != job.ID || cp.AudioSHA256 != hash || cp.ConfiguredProvider != exec.ConfiguredProvider || cp.ConfiguredModel != exec.ConfiguredModel || (cp.Result != nil && cp.Provider == "") {
			return transcriptionCheckpoint{}, "", fmt.Errorf("转录断点与冻结音频或配置不一致，需显式恢复")
		}
	}
	return cp, hash, nil
}

func (w *Worker) requestTranscription(ctx context.Context, job *models.ProcessingJob, p provider.TranscriptionProvider, exec *models.ProcessingJobExecution, path, hash, origin string) (transcriptionCheckpoint, error) {
	if p == nil {
		return transcriptionCheckpoint{}, fmt.Errorf("供应商不支持音频转录")
	}
	result, err := w.transcribeAudioPathWithCheckpoint(ctx, job.ID, p, path, hash, exec.ConfiguredProvider, exec.ConfiguredModel, func(c context.Context) error {
		// 每块之前重新检查运行控制与来源访问策略：长节目的权限变化、
		// Owner 暂停或停止必须在下一块之前生效，不能等整段结束。
		if err := w.store.CheckRunControl(c, job.ID); err != nil {
			return fmt.Errorf("分块转录边界检查: %w", err)
		}
		if err := w.enforceSourceSendPolicy(c, job); err != nil {
			return fmt.Errorf("检查来源访问策略: %w", err)
		}
		return w.store.MarkJobRemoteCallStarted(c, job.ID)
	})
	if err != nil {
		return transcriptionCheckpoint{}, fmt.Errorf("转录: %w", err)
	}
	if result == nil {
		return transcriptionCheckpoint{}, fmt.Errorf("转录响应为空")
	}
	model := result.Model
	if model == "" {
		model = "unknown"
	}
	return transcriptionCheckpoint{OriginJobID: origin, JobID: job.ID, AudioSHA256: hash, ConfiguredProvider: exec.ConfiguredProvider, ConfiguredModel: exec.ConfiguredModel, Provider: p.Name(), Model: model, Result: result, Usage: result.Usage}, nil
}

func (w *Worker) recordTranscriptionUsage(ctx context.Context, jobID, snapshot string, cp transcriptionCheckpoint) error {
	var err error
	cost, known := int64(0), false
	if cp.Provider != "openai" && cp.Provider != "groq" && (cp.Usage.InputUnits > 0 || cp.Usage.OutputUnits > 0) {
		cost, known, err = w.store.ResolveUsageCost(ctx, cp.Provider, cp.Model, cp.Usage.InputUnits, cp.Usage.OutputUnits)
		if err != nil {
			return err
		}
	}
	origin := cp.OriginJobID
	if origin == "" {
		origin = cp.JobID
	}
	if err := w.store.RecordUsageReceipt(ctx, models.UsageReceipt{ReceiptID: origin + ":transcription", AttemptID: origin + ":response", Operation: "transcription", Provider: cp.Provider, Model: cp.Model, InputUnits: cp.Usage.InputUnits, OutputUnits: cp.Usage.OutputUnits, CostCents: cost, CostKnown: known}); err != nil {
		return fmt.Errorf("转录响应记账: %w", err)
	}
	if cp.Provider == "openai" || cp.Provider == "groq" {
		if _, err := w.store.DB.ExecContext(ctx, `UPDATE usage_records SET unit_kind='audio_and_text_tokens' WHERE receipt_id=?`, origin+":transcription"); err != nil {
			return err
		}
	}
	duration := transcriptionAudioDuration(snapshot)
	if duration > 0 {
		if _, err := w.store.DB.ExecContext(ctx, `UPDATE usage_records SET audio_seconds=? WHERE receipt_id=?`, duration, origin+":transcription"); err != nil {
			return err
		}
	}
	if origin != jobID && known {
		_ = w.store.SettleBudget(ctx, origin, cost)
	}
	return nil
}

func transcriptionAudioDuration(snapshot string) float64 {
	var duration float64
	var audioSnapshot struct {
		DurationSeconds float64              `json:"duration_seconds"`
		AudioEstimate   *store.VoiceASRInput `json:"audio_estimate"`
	}
	if json.Unmarshal([]byte(snapshot), &audioSnapshot) == nil {
		duration = audioSnapshot.DurationSeconds
		if audioSnapshot.AudioEstimate != nil {
			duration = audioSnapshot.AudioEstimate.DurationSeconds
		}
	}
	return duration
}

func callTranscribeProvider(ctx context.Context, p provider.TranscriptionProvider, filePath string) (*provider.TranscriptResult, error) {
	if contextual, ok := p.(interface {
		TranscribeContext(context.Context, string) (*provider.TranscriptResult, error)
	}); ok {
		return contextual.TranscribeContext(ctx, filePath)
	}
	return p.Transcribe(filePath)
}

func (w *Worker) transcribeAudioPath(ctx context.Context, p provider.TranscriptionProvider, path string) (*provider.TranscriptResult, error) {
	return w.transcribeAudioPathWithCheckpoint(ctx, "", p, path, "", "", "", nil)
}

// transcribeAudioPathWithCheckpoint 转录单个文件；超过单次上传上限时自动分块。
// jobID 非空时，每完成一块立即把已完成块写入任务断点：恢复或重试只补未完成的块，
// 已计费块不遗失、也不自动重发（未知响应仍需显式重试）。
// beforeChunk 在每个分块发起前调用，用于重新检查来源访问策略与运行控制：
// 长节目分块转录可能持续很久，中途权限变化或 Owner 暂停必须在下一块之前生效。
func (w *Worker) transcribeAudioPathWithCheckpoint(ctx context.Context, jobID string, p provider.TranscriptionProvider, path, audioHash, configuredProvider, configuredModel string, beforeChunk func(context.Context) error) (*provider.TranscriptResult, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if fi.Size() <= maxTranscriptionUploadBytes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if beforeChunk != nil {
			if err := beforeChunk(ctx); err != nil {
				return nil, err
			}
		}
		return callTranscribeProvider(ctx, p, path)
	}
	duration, err := audioDuration(path)
	if err != nil {
		return nil, fmt.Errorf("分段转录探测时长: %w", err)
	}
	chunkDir, err := os.MkdirTemp(w.tempDir, "asr-chunks-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(chunkDir)
	chunks, err := sliceAudioChunks(path, chunkDir, duration, asrChunkSeconds)
	if err != nil {
		return nil, err
	}
	done := map[int]asrChunkCheckpoint{}
	if err := w.restoreTranscriptionChunks(ctx, jobID, audioHash, configuredProvider, configuredModel, chunks, done); err != nil {
		return nil, err
	}
	for i, ch := range chunks {
		if cp, ok := done[i]; ok && cp.Result != nil {
			continue
		}
		if err := w.transcribeCheckpointedChunk(ctx, jobID, p, audioHash, configuredProvider, configuredModel, beforeChunk, chunks, done, i, ch); err != nil {
			return nil, err
		}

	}
	return mergeChunkTranscripts(chunks, done), nil
}

func (w *Worker) restoreTranscriptionChunks(ctx context.Context, jobID, audioHash, configuredProvider, configuredModel string, chunks []audioChunk, done map[int]asrChunkCheckpoint) error {
	if jobID == "" {
		return nil
	}
	prior, pending, err := w.loadChunkCheckpoints(ctx, jobID, audioHash, configuredProvider, configuredModel)
	if err != nil {
		return err
	}
	for _, c := range prior {
		if c.Index < 0 || c.Index >= len(chunks) || c.OffsetSeconds != chunks[c.Index].OffsetSeconds || c.Result == nil {
			return fmt.Errorf("转录分块布局变化，需重新检查断点")
		}
		if _, duplicate := done[c.Index]; duplicate {
			return fmt.Errorf("转录断点含重复分块")
		}
		done[c.Index] = c
	}
	// 已发起但结果未知的块：可能已计费，不自动重发，显式失败让人决定。
	if pending != nil {
		if _, finished := done[pending.Index]; !finished {
			return fmt.Errorf("第 %d 个转录分块（起点 %.0f 秒）结果未知：可能已计费，自动恢复不会重发；请显式重试该任务", pending.Index+1, pending.OffsetSeconds)
		}
	}
	return nil
}

func (w *Worker) transcribeCheckpointedChunk(ctx context.Context, jobID string, p provider.TranscriptionProvider, audioHash, configuredProvider, configuredModel string, beforeChunk func(context.Context) error, chunks []audioChunk, done map[int]asrChunkCheckpoint, i int, ch audioChunk) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if beforeChunk != nil {
		if err := beforeChunk(ctx); err != nil {
			return err
		}
	}
	// 发起前先落盘"未知"标记：进程崩溃后不会把已计费块当成未调用而重发。
	if jobID != "" {
		if err := w.saveChunkCheckpoints(ctx, jobID, audioHash, configuredProvider, configuredModel, chunks, done, &asrChunkPending{Index: i, OffsetSeconds: ch.OffsetSeconds}); err != nil {
			return fmt.Errorf("持久化分块断点: %w", err)
		}
	}
	part, err := callTranscribeProvider(ctx, p, ch.Path)
	if err != nil {
		return fmt.Errorf("分块 %d 未收到可用转录，可能已计费，请显式重试: %w", i+1, err)
	}
	if part == nil {
		return fmt.Errorf("分块 %d 返回空转录，可能已计费，请显式重试", i+1)
	}
	done[i] = asrChunkCheckpoint{Index: i, OffsetSeconds: ch.OffsetSeconds, Result: part, Usage: part.Usage}
	if jobID != "" {
		if err := w.saveChunkCheckpoints(ctx, jobID, audioHash, configuredProvider, configuredModel, chunks, done, nil); err != nil {
			return fmt.Errorf("持久化分块断点: %w", err)
		}
	}
	return nil
}

// mergeChunkTranscripts 按分块顺序合并转录：时间戳加上块偏移，Segment ID 重新连续编号。
// 合并只在分块边界处发生，块内顺序与内容保持不变。
func mergeChunkTranscripts(chunks []audioChunk, done map[int]asrChunkCheckpoint) *provider.TranscriptResult {
	merged := &provider.TranscriptResult{}
	var texts []string
	segIndex := 0
	for i := range chunks {
		cp, ok := done[i]
		if !ok || cp.Result == nil {
			continue
		}
		part := cp.Result
		if merged.Language == "" && part.Language != "" {
			merged.Language = part.Language
		}
		if merged.Model == "" && part.Model != "" {
			merged.Model = part.Model
		}
		// 用量以断点单独持久化的 Usage 为准：TranscriptResult.Usage 不进入 JSON，
		// 恢复时 Result.Usage 为零，用它会让已计费块的用量遗失。
		usage := cp.Usage
		if usage.InputUnits == 0 && usage.OutputUnits == 0 {
			usage = part.Usage
		}
		merged.Usage.InputUnits += usage.InputUnits
		merged.Usage.OutputUnits += usage.OutputUnits
		merged.Usage.RetryCount += usage.RetryCount
		if t := strings.TrimSpace(part.Text); t != "" {
			texts = append(texts, t)
		}
		for _, seg := range part.Segments {
			segIndex++
			seg.ID = fmt.Sprintf("seg-%04d", segIndex)
			seg.Start += cp.OffsetSeconds
			seg.End += cp.OffsetSeconds
			merged.Segments = append(merged.Segments, seg)
		}
	}
	merged.Text = strings.Join(texts, " ")
	return merged
}

// loadChunkCheckpoints 读取同一任务、同一音频指纹与同一冻结配置的分块断点。
// 指纹或配置不一致时显式失败：既不复用别的音频或别的模型的响应，也不覆盖已计费证据。
func (w *Worker) loadChunkCheckpoints(ctx context.Context, jobID, audioHash, configuredProvider, configuredModel string) ([]asrChunkCheckpoint, *asrChunkPending, error) {
	if jobID == "" {
		return nil, nil, nil
	}
	exec, err := w.store.GetJobExecution(ctx, jobID)
	if err != nil || exec.CheckpointJSON == "" {
		return nil, nil, err
	}
	var cp transcriptionCheckpoint
	if err := json.Unmarshal([]byte(exec.CheckpointJSON), &cp); err != nil {
		return nil, nil, err
	}
	if cp.JobID != jobID || cp.AudioSHA256 != audioHash || cp.ConfiguredProvider != configuredProvider || cp.ConfiguredModel != configuredModel {
		return nil, nil, fmt.Errorf("分块断点与冻结音频或配置不一致，需显式恢复")
	}
	return cp.Chunks, cp.Pending, nil
}

// saveChunkCheckpoints 写入尚未合并的分块结果和等待确认的请求。
func (w *Worker) saveChunkCheckpoints(ctx context.Context, jobID, audioHash, configuredProvider, configuredModel string, chunks []audioChunk, done map[int]asrChunkCheckpoint, pending *asrChunkPending) error {
	list := make([]asrChunkCheckpoint, 0, len(done))
	for i := range chunks {
		if cp, ok := done[i]; ok {
			list = append(list, cp)
		}
	}
	cp := transcriptionCheckpoint{
		JobID: jobID, AudioSHA256: audioHash,
		ConfiguredProvider: configuredProvider, ConfiguredModel: configuredModel,
		Chunks: list, Pending: pending,
	}
	raw, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	// 断点写盘不能被任务取消打断：已计费块的记录必须落盘，否则恢复时会被当成未调用。
	// 与整段结果的持久化一致，用独立且有上限的上下文。
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return w.store.SaveJobCheckpoint(saveCtx, jobID, string(raw))
}
