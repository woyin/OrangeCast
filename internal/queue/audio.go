package queue

// 音频处理工具：码率选择、时长探测、转码、SHA256、扩展名推断。
// 从 worker.go 抽出，使 worker 聚焦于处理流水线与状态机，音频细节独立。

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

const (
	// maxTranscriptionUploadBytes 是单次 ASR 上传上限（Groq 25MB 限额的保守值）。
	maxTranscriptionUploadBytes int64 = 22 << 20
	// 长期播放音质与 ASR 上传限制分开：
	//   - EvidenceAudio 是长期保存、可独立播放的证据音频，按播放音质下限（32kbps）转码；
	//   - ASR 上传只在需要时切块，块码率单独选择，不影响证据音质。
	// 旧版把两者绑在同一个"能塞进 25MB"的码率上，长节目被迫降到 16kbps。
	minEvidenceBitrateKbps            = 32
	maxEvidenceBitrateKbps            = 64
	chunkedEvidenceBitrateKbps        = 48
	maxChunkedEvidenceDurationSeconds = 12 * 3600
	// asrChunkSeconds 单个 ASR 分块时长（40 分钟）；分块数由总时长决定。
	asrChunkSeconds     = 2400.0
	asrChunkBitrateKbps = 24
	// asrChunkSilenceSearchSeconds 切点静音搜索窗口：在理想切点前这么多秒内寻找静音。
	asrChunkSilenceSearchSeconds = 20.0
	// asrChunkSilenceNoiseDb 静音判定的噪声阈值（dBFS）。
	asrChunkSilenceNoiseDb = -35.0
	// asrChunkSilenceMinDuration 视为可切静音的最短持续时长。
	asrChunkSilenceMinDuration = 0.35
)

// evidenceBitrateKbps 选择长期播放用的 EvidenceAudio 码率：
// 短节目用标准 64kbps，长节目降一档但仍不低于播放音质下限 32kbps。
// 返回错误只表示时长非法或超出可处理范围，不再因为"塞不进上传上限"而降到不可听。
func evidenceBitrateKbps(durationSeconds float64) (int, error) {
	if durationSeconds <= 0 {
		return 0, fmt.Errorf("音频时长无效: %.3f", durationSeconds)
	}
	if durationSeconds > maxChunkedEvidenceDurationSeconds {
		return 0, fmt.Errorf("音频时长 %.0f 秒超过可处理上限 %d 秒", durationSeconds, maxChunkedEvidenceDurationSeconds)
	}
	// 每小时 1MB 的播放预算：≥2 小时降到 32kbps，其余保持 48/64kbps。
	switch {
	case durationSeconds <= 60*60:
		return maxEvidenceBitrateKbps, nil
	case durationSeconds <= 2*60*60:
		return 48, nil
	default:
		return minEvidenceBitrateKbps, nil
	}
}

// audioDuration 用 ffprobe 读取原始输入时长，以便选择 EvidenceAudio 的码率。
func audioDuration(path string) (float64, error) {
	cmd := exec.Command("ffprobe", "-v", "error", "-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", path)
	out, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	duration, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return 0, err
	}
	return duration, nil
}

// transcodeAudio 用给定码率转码为 16kHz 单声道 MP3。
func transcodeAudio(in, out string, bitrateKbps int) error {
	cmd := exec.Command("ffmpeg", "-y", "-i", in,
		"-ac", "1",
		"-ar", "16000",
		"-b:a", fmt.Sprintf("%dk", bitrateKbps),
		"-f", "mp3",
		out,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", stderr.String(), err)
	}
	return nil
}

// guessAudioExt 根据音频 URL 后缀推断扩展名，未知类型回退到 .mp3。
// 用于 downloadAudio 把临时下载文件命名得正确，便于 ffmpeg 识别封装格式。
func guessAudioExt(url string) string {
	low := strings.ToLower(url)
	for _, e := range []string{".mp3", ".m4a", ".wav", ".aac", ".ogg"} {
		if strings.HasSuffix(low, e) {
			return e
		}
	}
	return ".mp3"
}

// audioChunk 一个待上传的 ASR 分块。OffsetSeconds 是块内第 0 秒在整集中的位置，
// 转录结果的时间戳必须加上它才是整集时间。
type audioChunk struct {
	Path          string
	OffsetSeconds float64
}

// chunkBoundaries 计算分块切点（秒，含 0 与总时长）。理想切点 = n × chunkSeconds。
// 传 silenceFinder 时优先把切点后移到最近的静音起点，避免把一句话切成两半；
// 搜索范围有界（asrChunkSilenceSearchSeconds），找不到静音就退回理想切点。
// 切点严格递增且都在 (0, duration) 内，因此分块数量与覆盖范围确定。
func chunkBoundaries(durationSeconds, chunkSeconds float64, silenceFinder func(from, to float64) (float64, bool)) ([]float64, error) {
	if durationSeconds <= 0 || chunkSeconds <= 0 {
		return nil, fmt.Errorf("无效切块时长: duration=%.1f chunk=%.1f", durationSeconds, chunkSeconds)
	}
	points := []float64{0}
	prev := 0.0
	for ideal := chunkSeconds; ideal < durationSeconds; ideal += chunkSeconds {
		cut := ideal
		if silenceFinder != nil {
			if at, ok := silenceFinder(ideal, math.Min(ideal+asrChunkSilenceSearchSeconds, durationSeconds)); ok && at > prev+1 {
				cut = at
			}
		}
		if cut <= prev {
			cut = ideal
		}
		points = append(points, cut)
		prev = cut
	}
	points = append(points, durationSeconds)
	return points, nil
}

// ffmpegSilenceFinder 在 [from,to) 内用 ffmpeg silencedetect 找第一个静音起点。
// 返回绝对秒数；ffmpeg 不可用或没有静音时返回 false，调用方退回理想切点。
func ffmpegSilenceFinder(inPath string) func(from, to float64) (float64, bool) {
	return func(from, to float64) (float64, bool) {
		if to <= from {
			return 0, false
		}
		cmd := exec.Command("ffmpeg", "-hide_banner", "-nostats", "-ss", fmt.Sprintf("%.3f", from),
			"-t", fmt.Sprintf("%.3f", to-from), "-i", inPath,
			"-af", fmt.Sprintf("silencedetect=noise=%.0fdB:d=%.2f", asrChunkSilenceNoiseDb, asrChunkSilenceMinDuration),
			"-f", "null", os.DevNull)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return 0, false
		}
		return parseFirstSilenceStart(string(out), from)
	}
}

// parseFirstSilenceStart 从 silencedetect 输出中解析第一个 silence_start（相对片段 + 起点偏移）。
func parseFirstSilenceStart(output string, offset float64) (float64, bool) {
	for _, line := range strings.Split(output, "\n") {
		idx := strings.Index(line, "silence_start:")
		if idx < 0 {
			continue
		}
		value := strings.TrimSpace(line[idx+len("silence_start:"):])
		if fields := strings.Fields(value); len(fields) > 0 {
			value = fields[0]
		}
		seconds, err := strconv.ParseFloat(value, 64)
		if err != nil {
			continue
		}
		return offset + seconds, true
	}
	return 0, false
}

// sliceAudioChunks 按切点把长音频切成可单次上传的分块。每个分块独立转码为
// 16kHz 单声道 MP3，码率由 asrChunkBitrateKbps 决定，与证据音频音质无关。
func sliceAudioChunks(inPath, outDir string, durationSeconds, chunkSeconds float64) ([]audioChunk, error) {
	return sliceAudioChunksWithSilence(inPath, outDir, durationSeconds, chunkSeconds, ffmpegSilenceFinder(inPath))
}

func sliceAudioChunksWithSilence(inPath, outDir string, durationSeconds, chunkSeconds float64, silenceFinder func(from, to float64) (float64, bool)) ([]audioChunk, error) {
	points, err := chunkBoundaries(durationSeconds, chunkSeconds, silenceFinder)
	if err != nil {
		return nil, err
	}
	chunks := make([]audioChunk, 0, len(points)-1)
	for idx := 0; idx+1 < len(points); idx++ {
		start, end := points[idx], points[idx+1]
		chunkPath := fmt.Sprintf("%s/asr-chunk-%03d.mp3", strings.TrimRight(outDir, "/"), idx)
		cmd := exec.Command("ffmpeg", "-y", "-ss", fmt.Sprintf("%.3f", start), "-t", fmt.Sprintf("%.3f", end-start),
			"-i", inPath, "-ac", "1", "-ar", "16000", "-b:a", fmt.Sprintf("%dk", asrChunkBitrateKbps), "-f", "mp3", chunkPath)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			for _, c := range chunks {
				_ = os.Remove(c.Path)
			}
			return nil, fmt.Errorf("切分转录分片 %d: %s: %w", idx, stderr.String(), err)
		}
		chunks = append(chunks, audioChunk{Path: chunkPath, OffsetSeconds: start})
	}
	return chunks, nil
}
