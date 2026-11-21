package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/filehash"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
)

// TestAudioDuration_InvalidFile 验证 ffprobe 对不存在的文件返回错误。
// 覆盖 audioDuration 中 cmd.Output 失败分支。
func TestAudioDuration_InvalidFile(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe 不可用")
	}
	if _, err := audioDuration(filepath.Join(t.TempDir(), "missing.mp3")); err == nil {
		t.Fatal("ffprobe 对不存在的文件应报错")
	}
}

// TestAudioDuration_NonNumericOutput 验证 ffprobe 输出非数字时返回错误。
// 覆盖 audioDuration 中 ParseFloat 失败分支。
func TestAudioDuration_NonNumericOutput(t *testing.T) {
	// 用一个无法解析的输入：目录路径让 ffprobe 报错，或直接跳过。
	// ParseFloat 分支难以直接触发（需要伪造 ffprobe 输出），此处验证
	// 对目录路径 ffprobe 会失败并返回 err（覆盖 cmd.Output err 分支）。
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe 不可用")
	}
	if _, err := audioDuration(t.TempDir()); err == nil {
		t.Fatal("ffprobe 对目录应报错")
	}
}

// TestTranscodeAudio_InvalidInput 验证 ffmpeg 对不存在的输入返回错误。
// 覆盖 transcodeAudio 中 cmd.Run 失败分支。
func TestTranscodeAudio_InvalidInput(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg 不可用")
	}
	out := filepath.Join(t.TempDir(), "out.mp3")
	if err := transcodeAudio(filepath.Join(t.TempDir(), "missing.mp3"), out, 64); err == nil {
		t.Fatal("ffmpeg 对不存在的输入应报错")
	}
}

// TestAudioDuration_ParseFloatFail 验证 ffprobe 输出非数字时 ParseFloat 失败返回错误。
// 覆盖 audioDuration 中 strconv.ParseFloat 失败分支。
// 通过在 PATH 前置一个伪造 ffprobe 脚本（输出非数字）触发。
func TestAudioDuration_ParseFloatFail(t *testing.T) {
	// 构造一个伪造 ffprobe 可执行脚本
	binDir := t.TempDir()
	fake := filepath.Join(binDir, "ffprobe")
	script := "#!/bin/sh\necho 'not-a-number'\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := audioDuration("ignored.mp3"); err == nil {
		t.Fatal("ffprobe 输出非数字应报错")
	}
}

// TestSliceAudioChunks_ValidationAndFakeFFmpeg 验证超长音频分片参数校验与成功/失败路径。
func TestSliceAudioChunks_ValidationAndFakeFFmpeg(t *testing.T) {
	if _, err := sliceAudioChunks("in.mp3", t.TempDir(), 0, 60); err == nil {
		t.Fatal("非正时长应报错")
	}
	binDir := t.TempDir()
	okFFmpeg := filepath.Join(binDir, "ffmpeg")
	script := "#!/bin/sh\nfor last; do :; done\nprintf 'chunk' > \"$last\"\n"
	if err := os.WriteFile(okFFmpeg, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	outDir := t.TempDir()
	chunks, err := sliceAudioChunks("in.mp3", outDir, 5000, 2400)
	if err != nil || len(chunks) != 3 {
		t.Fatalf("期望 3 个分片, got=%d err=%v", len(chunks), err)
	}
	if chunks[0].OffsetSeconds != 0 || chunks[1].OffsetSeconds != 2400 || chunks[2].OffsetSeconds != 4800 {
		t.Errorf("分片偏移错误: %+v", chunks)
	}
	failFFmpeg := "#!/bin/sh\nfor last; do :; done\ncase \"$last\" in *chunk-000.mp3) printf 'chunk' > \"$last\" ;; *) echo 'boom' >&2; exit 1 ;; esac\n"
	_ = os.WriteFile(okFFmpeg, []byte(failFFmpeg), 0o755)
	failedDir := t.TempDir()
	if _, err := sliceAudioChunks("in.mp3", failedDir, 5000, 2400); err == nil {
		t.Fatal("ffmpeg 失败时 sliceAudioChunks 应报错")
	}
	if leftovers, err := os.ReadDir(failedDir); err != nil || len(leftovers) != 0 {
		t.Fatalf("切块失败应清理已完成文件: %v %v", leftovers, err)
	}
}

// TestChunkBoundaries_PrefersSilenceAndCoversWholeProgram 验证切点优先静音、
// 切点递增、覆盖 [0,duration] 全长（含节目后半段），且找不到静音时退回理想切点。
func TestChunkBoundaries_PrefersSilenceAndCoversWholeProgram(t *testing.T) {
	duration := 7200.0
	points, err := chunkBoundaries(duration, asrChunkSeconds, func(from, to float64) (float64, bool) {
		if from > 4800 {
			return 0, false
		}
		return from + 3.5, true
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 4 {
		t.Fatalf("2 小时节目按 40 分钟应分 3 块，实际边界 %v", points)
	}
	if points[0] != 0 || points[len(points)-1] != duration {
		t.Fatalf("切点必须覆盖全长: %v", points)
	}
	for i := 1; i < len(points)-1; i++ {
		if points[i] != float64(i)*asrChunkSeconds+3.5 {
			t.Errorf("第 %d 个切点应落在静音起点: %v", i, points)
		}
	}
	for i := 1; i < len(points); i++ {
		if points[i] <= points[i-1] {
			t.Fatalf("切点必须严格递增: %v", points)
		}
	}
	// 找不到静音时退回理想切点。
	fallback, err := chunkBoundaries(duration, asrChunkSeconds, func(from, to float64) (float64, bool) { return 0, false })
	if err != nil {
		t.Fatal(err)
	}
	if fallback[1] != asrChunkSeconds || fallback[2] != 2*asrChunkSeconds {
		t.Fatalf("无静音时应退回理想切点: %v", fallback)
	}
	if _, err := chunkBoundaries(0, asrChunkSeconds, nil); err == nil {
		t.Fatal("非正时长应报错")
	}
}

// TestParseFirstSilenceStart 验证 silencedetect 输出解析（含相对偏移）。
func TestParseFirstSilenceStart(t *testing.T) {
	output := "[silencedetect @ 0x1] silence_start: 12.345\n[silencedetect @ 0x1] silence_end: 13.1 | silence_duration: 0.755"
	got, ok := parseFirstSilenceStart(output, 2400)
	if !ok || got != 2412.345 {
		t.Fatalf("静音起点解析错误: %v %v", got, ok)
	}
	if _, ok := parseFirstSilenceStart("noise\nsilence_start: broken", 0); ok {
		t.Fatal("没有静音时不应返回切点")
	}
}

func TestTranscribeAudioPath_RejectsDamagedCheckpoint(t *testing.T) {
	s, w := newTestWorker(t)
	ctx := t.Context()
	ft := &failingChunkTranscriber{failAt: -1}
	path := filepath.Join(w.evidenceDir, "broken.mp3")
	if _, err := w.transcribeAudioPath(ctx, ft, path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("缺失音频: %v", err)
	}
	if err := os.WriteFile(path, make([]byte, maxTranscriptionUploadBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	probe, encoder := filepath.Join(bin, "ffprobe"), filepath.Join(bin, "ffmpeg")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(probe, "exit 1\n")
	if _, err := w.transcribeAudioPath(ctx, ft, path); err == nil || !strings.Contains(err.Error(), "探测时长") {
		t.Fatalf("探测失败应在供应商前停止: %v", err)
	}
	write(probe, "echo 5000\n")
	oldTemp := w.tempDir
	w.tempDir = filepath.Join(oldTemp, "missing")
	if _, err := w.transcribeAudioPath(ctx, ft, path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("工作目录不存在: %v", err)
	}
	w.tempDir = oldTemp
	write(encoder, "exit 1\n")
	if _, err := w.transcribeAudioPath(ctx, ft, path); err == nil || !strings.Contains(err.Error(), "切分转录分片") {
		t.Fatalf("分片失败应在供应商前停止: %v", err)
	}
	write(encoder, "for last; do :; done\nprintf chunk > \"$last\"\n")
	job, err := s.EnqueueJob(ctx, models.SourceEpisode, seedEpisode(t, s), models.JobTranscribe)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ raw, want string }{
		{`{`, "unexpected end"},
		{`{"job_id":"wrong","audio_sha256":"frozen"}`, "冻结音频或配置不一致"},
		{fmt.Sprintf(`{"job_id":%q,"audio_sha256":"frozen","chunks":[{"index":1,"offset_seconds":123,"result":{}}]}`, job.ID), "分块布局变化"},
		{fmt.Sprintf(`{"job_id":%q,"audio_sha256":"frozen","chunks":[{"index":0,"result":{}},{"index":0,"result":{}}]}`, job.ID), "重复分块"},
	} {
		if err := s.SaveJobCheckpoint(ctx, job.ID, tc.raw); err != nil {
			t.Fatal(err)
		}
		if _, err := w.transcribeAudioPathWithCheckpoint(ctx, job.ID, ft, path, "frozen", "", "", nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("损坏的断点应报 %q: %v", tc.want, err)
		}
	}
	if ft.calls != 0 {
		t.Fatalf("拒绝前误调供应商: %d", ft.calls)
	}
}

type chunkFakeTranscriber struct{ calls int }

func (f *chunkFakeTranscriber) Name() string { return "groq" }
func (f *chunkFakeTranscriber) Transcribe(filePath string) (*provider.TranscriptResult, error) {
	f.calls++
	return &provider.TranscriptResult{
		Language: "zh",
		Text:     "段落",
		Model:    "whisper-large-v3",
		Usage:    provider.TaskUsage{InputUnits: 10, OutputUnits: 5},
		Segments: []provider.Segment{{ID: "seg-0001", Start: 1.0, End: 5.0, Text: "段落"}},
	}, nil
}

// TestTranscribeAudioPath_ChunkedCheckpointResumesWithoutReplay 验证分块断点：
// 一块完成后失败，恢复只补未完成块，已计费块不重发；时间偏移按块累加正确。
func TestTranscribeAudioPath_ChunkedCheckpointResumesWithoutReplay(t *testing.T) {
	binDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(binDir, "ffprobe"), []byte("#!/bin/sh\necho '5000'\n"), 0o755)
	_ = os.WriteFile(filepath.Join(binDir, "ffmpeg"), []byte("#!/bin/sh\nfor last; do :; done\nprintf 'chunk' > \"$last\"\n"), 0o755)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	s, w := newTestWorker(t)
	ctx := t.Context()
	bigPath := filepath.Join(w.evidenceDir, "big.mp3")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxTranscriptionUploadBytes + 1024); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	hash, err := filehash.SHA256(bigPath)
	if err != nil {
		t.Fatal(err)
	}

	// 需要一个真实任务行承载断点。
	episode := seedEpisode(t, s)
	if err := s.UpsertEvidenceAudio(ctx, models.SourceEpisode, episode, filepath.Base(bigPath), "mp3", maxTranscriptionUploadBytes+1024, hash); err != nil {
		t.Fatal(err)
	}
	job, err := s.EnqueueJob(ctx, models.SourceEpisode, episode, models.JobTranscribe)
	if err != nil {
		t.Fatal(err)
	}
	ft := &failingChunkTranscriber{failAt: 1}
	w.WithBundleResolver(func(*models.ProcessingJob) (*provider.ProviderBundle, error) {
		return &provider.ProviderBundle{Transcription: ft}, nil
	})
	if err := w.ProcessOne(ctx); err != nil {
		t.Fatal(err)
	}
	if ft.calls != 2 {
		t.Fatalf("第一块完成、第二块失败，应调用 2 次，实际 %d", ft.calls)
	}
	ex, err := s.GetJobExecution(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	var cp transcriptionCheckpoint
	if err := json.Unmarshal([]byte(ex.CheckpointJSON), &cp); err != nil || len(cp.Chunks) != 1 || cp.Chunks[0].Index != 0 || cp.Pending == nil || cp.Pending.Index != 1 {
		t.Fatalf("已完成块必须落盘断点: %+v %v", cp.Chunks, err)
	}

	// 只有显式重试创建新任务。前一任务保留未知边界和原分块响应。
	retry, err := s.RetrySourceTranscription(ctx, models.SourceEpisode, episode)
	if err != nil || retry == nil || retry.ID == job.ID {
		t.Fatalf("重试应创建独立任务: %+v %v", retry, err)
	}
	if duplicate, err := s.RetrySourceTranscription(ctx, models.SourceEpisode, episode); err != nil || duplicate != nil {
		t.Fatalf("重复提交重试: %+v %v", duplicate, err)
	}
	ft.failAt = -1
	if err := w.ProcessOne(ctx); err != nil {
		t.Fatal(err)
	}
	unchanged, err := s.GetJobExecution(ctx, job.ID)
	if err != nil || unchanged.CheckpointJSON != ex.CheckpointJSON {
		t.Fatalf("旧断点已被覆盖: %+v %v", unchanged, err)
	}
	newExec, err := s.GetJobExecution(ctx, retry.ID)
	if err != nil {
		t.Fatal(err)
	}
	var recovered transcriptionCheckpoint
	if err := json.Unmarshal([]byte(newExec.CheckpointJSON), &recovered); err != nil || recovered.Result == nil {
		t.Fatalf("重试没有完成转录: %+v %v", recovered, err)
	}
	res := recovered.Result
	res.Usage = recovered.Usage
	if ft.calls != 4 {
		t.Fatalf("恢复应只补未完成的两块（总调用 4 次），实际 %d", ft.calls)
	}
	if len(res.Segments) != 3 {
		t.Fatalf("三块应各产生一个片段，实际 %d", len(res.Segments))
	}
	// 时间偏移必须按块累加：块 0 起点 0、块 1 起点 2400、块 2 起点 4800。
	for i, want := range []float64{0, asrChunkSeconds, 2 * asrChunkSeconds} {
		if res.Segments[i].Start != want+1 || res.Segments[i].End != want+5 {
			t.Errorf("第 %d 块时间偏移错误: %+v（期望起点 %.1f）", i, res.Segments[i], want+1)
		}
		if res.Segments[i].ID != fmt.Sprintf("seg-%04d", i+1) {
			t.Errorf("分块合并后 Segment ID 应连续: %s", res.Segments[i].ID)
		}
	}
	// 第一次运行完成块 0（10/5），第二次补块 1、2（20/10）；恢复只补缺失块，
	// 因此合计仍是 3 块的真实用量，不因重跑翻倍。
	if res.Usage.InputUnits != 30 || res.Usage.OutputUnits != 15 {
		t.Errorf("分块用量应聚合为 3 块合计: %+v", res.Usage)
	}
}

// failingChunkTranscriber 在第 failAt 次调用（0 基）返回错误；failAt<0 时全部成功。
type failingChunkTranscriber struct {
	calls  int
	failAt int
}

func (f *failingChunkTranscriber) Name() string { return "groq" }
func (f *failingChunkTranscriber) Transcribe(string) (*provider.TranscriptResult, error) {
	return nil, errors.New("应使用 TranscribeContext")
}
func (f *failingChunkTranscriber) TranscribeContext(context.Context, string) (*provider.TranscriptResult, error) {
	idx := f.calls
	f.calls++
	if idx == f.failAt {
		return nil, errors.New("chunk failed")
	}
	return &provider.TranscriptResult{
		Language: "zh",
		Text:     fmt.Sprintf("块%d", idx),
		Model:    "whisper-large-v3",
		Usage:    provider.TaskUsage{InputUnits: 10, OutputUnits: 5},
		Segments: []provider.Segment{{ID: "seg-0001", Start: 1.0, End: 5.0, Text: fmt.Sprintf("块%d", idx)}},
	}, nil
}

// TestTranscribeAudioPath_UnknownChunkRequiresExplicitRetry 验证崩溃后留下的未知分块
// 不会被自动重发（可能已计费），并给出可操作提示。
func TestTranscribeAudioPath_UnknownChunkRequiresExplicitRetry(t *testing.T) {
	binDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(binDir, "ffprobe"), []byte("#!/bin/sh\necho '5000'\n"), 0o755)
	_ = os.WriteFile(filepath.Join(binDir, "ffmpeg"), []byte("#!/bin/sh\nfor last; do :; done\nprintf 'chunk' > \"$last\"\n"), 0o755)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	s, w := newTestWorker(t)
	ctx := t.Context()
	bigPath := filepath.Join(w.evidenceDir, "big.mp3")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxTranscriptionUploadBytes + 1024); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	hash, err := filehash.SHA256(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	episode := seedEpisode(t, s)
	if err := s.UpsertEvidenceAudio(ctx, models.SourceEpisode, episode, filepath.Base(bigPath), "mp3", maxTranscriptionUploadBytes+1024, hash); err != nil {
		t.Fatal(err)
	}
	job, err := s.EnqueueJob(ctx, models.SourceEpisode, episode, models.JobTranscribe)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNextJob(ctx, leaseDuration); err != nil {
		t.Fatal(err)
	}

	// 模拟"已发起第 1 块、进程崩溃"：断点只有未知标记，没有已完成块。
	crash, _ := json.Marshal(transcriptionCheckpoint{
		JobID: job.ID, AudioSHA256: hash, ConfiguredProvider: "groq", ConfiguredModel: "whisper-large-v3",
		Pending: &asrChunkPending{Index: 0, OffsetSeconds: 0},
	})
	if err := s.SaveJobCheckpoint(ctx, job.ID, string(crash)); err != nil {
		t.Fatal(err)
	}

	ft := &failingChunkTranscriber{failAt: -1}
	_, err = w.transcribeAudioPathWithCheckpoint(ctx, job.ID, ft, bigPath, hash, "groq", "whisper-large-v3", nil)
	if err == nil || !strings.Contains(err.Error(), "结果未知") {
		t.Fatalf("未知分块必须要求显式重试: %v", err)
	}
	if ft.calls != 0 {
		t.Fatalf("未知分块不得自动重发，实际调用 %d 次", ft.calls)
	}
	if err := s.ResetRunningOnStartup(ctx); err != nil {
		t.Fatal(err)
	}
	w.WithBundleResolver(func(*models.ProcessingJob) (*provider.ProviderBundle, error) {
		t.Fatal("未知请求恢复不应准备供应商")
		return nil, nil
	})
	if err := w.ProcessOne(ctx); err != nil {
		t.Fatal(err)
	}
	ex, err := s.GetJobExecution(ctx, job.ID)
	if err != nil || ex.ResultState != models.JobResultUnknown || ex.CheckpointJSON != string(crash) {
		t.Fatalf("未知断点应保留并明确标为未知: %+v %v", ex, err)
	}
}

// TestTranscribeAudioPath_CancelKeepsFinishedChunks 验证分块转录处理取消：
// 取消后已完成的块保留在断点里（不遗失），恢复只补剩余块，不重发已计费块。
func TestTranscribeAudioPath_CancelKeepsFinishedChunks(t *testing.T) {
	binDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(binDir, "ffprobe"), []byte("#!/bin/sh\necho '5000'\n"), 0o755)
	_ = os.WriteFile(filepath.Join(binDir, "ffmpeg"), []byte("#!/bin/sh\nfor last; do :; done\nprintf 'chunk' > \"$last\"\n"), 0o755)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	s, w := newTestWorker(t)
	bigPath := filepath.Join(w.evidenceDir, "big.mp3")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxTranscriptionUploadBytes + 1024); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	hash, err := filehash.SHA256(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	episode := seedEpisode(t, s)
	if err := s.UpsertEvidenceAudio(t.Context(), models.SourceEpisode, episode, filepath.Base(bigPath), "mp3", maxTranscriptionUploadBytes+1024, hash); err != nil {
		t.Fatal(err)
	}
	job, err := s.EnqueueJob(t.Context(), models.SourceEpisode, episode, models.JobTranscribe)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ft := &cancelAfterFirstChunk{cancel: cancel}
	w.WithBundleResolver(func(*models.ProcessingJob) (*provider.ProviderBundle, error) {
		return &provider.ProviderBundle{Transcription: ft}, nil
	})
	if err := w.ProcessOne(ctx); err != nil {
		t.Fatal(err)
	}
	if ft.calls != 1 {
		t.Fatalf("取消应只影响后续块，实际调用 %d 次", ft.calls)
	}
	ex, err := s.GetJobExecution(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	var cp transcriptionCheckpoint
	if err := json.Unmarshal([]byte(ex.CheckpointJSON), &cp); err != nil || len(cp.Chunks) != 1 {
		t.Fatalf("取消后已完成块不得遗失: raw=%q chunks=%+v err=%v", ex.CheckpointJSON, cp.Chunks, err)
	}

	// 模拟应用重启。真正的 Worker 必须读取部分断点并只申请后两块。
	if err := s.ResetRunningOnStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	ft2 := &failingChunkTranscriber{failAt: -1}
	w.WithBundleResolver(func(*models.ProcessingJob) (*provider.ProviderBundle, error) {
		return &provider.ProviderBundle{Transcription: ft2}, nil
	})
	if err := w.ProcessOne(t.Context()); err != nil {
		t.Fatal(err)
	}
	latest, err := s.GetJobExecution(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	var finished transcriptionCheckpoint
	if err := json.Unmarshal([]byte(latest.CheckpointJSON), &finished); err != nil || finished.Result == nil {
		t.Fatalf("重启后的 Worker 未应用完整结果: %v %+v", err, finished)
	}
	if ft2.calls != 2 || len(finished.Result.Segments) != 3 || finished.Usage.InputUnits != 30 {
		t.Fatalf("恢复应只补两块且总费用含三块: calls=%d, result=%+v", ft2.calls, finished)
	}
}

// cancelAfterFirstChunk 在第一块成功后取消上下文，模拟关机/停止。
type cancelAfterFirstChunk struct {
	calls  int
	cancel context.CancelFunc
}

func (c *cancelAfterFirstChunk) Name() string { return "groq" }
func (c *cancelAfterFirstChunk) Transcribe(string) (*provider.TranscriptResult, error) {
	return nil, errors.New("应使用 TranscribeContext")
}
func (c *cancelAfterFirstChunk) TranscribeContext(ctx context.Context, _ string) (*provider.TranscriptResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.calls++
	if c.calls == 1 {
		c.cancel()
	}
	return &provider.TranscriptResult{
		Text:     "块",
		Model:    "whisper-large-v3",
		Usage:    provider.TaskUsage{InputUnits: 10, OutputUnits: 5},
		Segments: []provider.Segment{{ID: "seg-0001", Start: 1.0, End: 5.0, Text: "块"}},
	}, nil
}

// TestTranscribeAudioPath_PermissionChangeStopsBeforeNextChunk 验证分块转录期间
// 权限变化在下一块之前生效：不继续外发、已计费块不遗失，也不需要重发前面的块。
func TestTranscribeAudioPath_PermissionChangeStopsBeforeNextChunk(t *testing.T) {
	binDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(binDir, "ffprobe"), []byte("#!/bin/sh\necho '5000'\n"), 0o755)
	_ = os.WriteFile(filepath.Join(binDir, "ffmpeg"), []byte("#!/bin/sh\nfor last; do :; done\nprintf 'chunk' > \"$last\"\n"), 0o755)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	s, w := newTestWorker(t)
	ctx := t.Context()
	bigPath := filepath.Join(t.TempDir(), "big.mp3")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxTranscriptionUploadBytes + 1024); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	hash, err := filehash.SHA256(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	episode := seedEpisode(t, s)
	job, err := s.EnqueueJob(ctx, models.SourceEpisode, episode, models.JobTranscribe)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNextJob(ctx, leaseDuration); err != nil {
		t.Fatal(err)
	}

	ft := &failingChunkTranscriber{failAt: -1}
	gateCalls := 0
	gate := func(context.Context) error {
		gateCalls++
		if gateCalls > 1 {
			return errors.New("来源访问策略禁止发送至 groq")
		}
		return nil
	}
	_, err = w.transcribeAudioPathWithCheckpoint(ctx, job.ID, ft, bigPath, hash, "groq", "whisper-large-v3", gate)
	if err == nil || !strings.Contains(err.Error(), "访问策略") {
		t.Fatalf("权限变化应阻止后续分块: %v", err)
	}
	if ft.calls != 1 || gateCalls != 2 {
		t.Fatalf("只应完成第 1 块并停止: calls=%d gates=%d", ft.calls, gateCalls)
	}
	ex, err := s.GetJobExecution(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	var cp transcriptionCheckpoint
	if err := json.Unmarshal([]byte(ex.CheckpointJSON), &cp); err != nil || len(cp.Chunks) != 1 {
		t.Fatalf("已计费块必须保留: %+v %v", cp.Chunks, err)
	}
}

// TestTranscribeAudioPath_ChunkedLargeFile 验证超过单次上传上限的大音频自动分片转录并偏移时间戳。
func TestTranscribeAudioPath_ChunkedLargeFile(t *testing.T) {
	binDir := t.TempDir()
	ffprobeScript := "#!/bin/sh\necho '3000'\n"
	ffmpegScript := "#!/bin/sh\nfor last; do :; done\nprintf 'chunk' > \"$last\"\n"
	_ = os.WriteFile(filepath.Join(binDir, "ffprobe"), []byte(ffprobeScript), 0o755)
	_ = os.WriteFile(filepath.Join(binDir, "ffmpeg"), []byte(ffmpegScript), 0o755)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	w := &Worker{tempDir: t.TempDir()}
	bigPath := filepath.Join(t.TempDir(), "big.mp3")
	bigFile, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := bigFile.Truncate(maxTranscriptionUploadBytes + 1024); err != nil {
		bigFile.Close()
		t.Fatal(err)
	}
	bigFile.Close()

	ft := &chunkFakeTranscriber{}
	res, err := w.transcribeAudioPath(context.Background(), ft, bigPath)
	if err != nil {
		t.Fatalf("transcribeAudioPath: %v", err)
	}
	if ft.calls != 2 || len(res.Segments) != 2 {
		t.Fatalf("期望 2 次分片转录，got calls=%d segs=%d", ft.calls, len(res.Segments))
	}
	if res.Segments[0].ID != "seg-0001" || res.Segments[0].Start != 1.0 || res.Segments[1].ID != "seg-0002" || res.Segments[1].Start != 2401.0 {
		t.Errorf("分片时间偏移或编号错误: %+v", res.Segments)
	}
	if res.Usage.InputUnits != 20 || res.Usage.OutputUnits != 10 {
		t.Errorf("分片用量聚合错误: %+v", res.Usage)
	}
}
