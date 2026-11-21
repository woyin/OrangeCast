package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/woyin/orangecast/internal/store"
)

// cleanupTimeout 是清理循环测试的等待上限，防止测试无限挂起。
const cleanupTimeout = 5 * time.Second

// TestRunPeriodicCleanup 验证清理循环启动即执行一次、按间隔再次执行，
// 且 ctx 取消后退出并不再调用清理函数。
func TestRunPeriodicCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	calls := make(chan struct{}, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runPeriodicCleanup(ctx, 10*time.Millisecond, func(context.Context) error {
			calls <- struct{}{}
			return nil
		})
	}()

	// 启动时应立即清理一次（不依赖定时器）。
	select {
	case <-calls:
	case <-time.After(cleanupTimeout):
		t.Fatal("启动时应立即执行一次清理")
	}
	// 定时器到点后应再次清理。
	select {
	case <-calls:
	case <-time.After(cleanupTimeout):
		t.Fatal("应按间隔再次执行清理")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(cleanupTimeout):
		t.Fatal("ctx 取消后清理循环应退出")
	}
	// 退出后不应再有清理调用。
	select {
	case <-calls:
		t.Fatal("循环退出后不应继续执行清理")
	case <-time.After(50 * time.Millisecond):
	}
}

// prewarmLog 收集 reportKnowledgePrewarm 写出的账目行，供断言跳过原因与成功字段。
type prewarmLog struct{ lines []string }

func (l *prewarmLog) logf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

// TestReportKnowledgePrewarm_RecordsOutcome 验证预热账目的五种结局各写各的原因：
// 取消与无索引静默，失败与质量门禁跳过写明原因，成功写明窗口/对象/编码/用时。
func TestReportKnowledgePrewarm_RecordsOutcome(t *testing.T) {
	loaded := &store.EmbeddingPrewarmReport{ConfigID: "cfg-1", Encoding: "int8-per-vector-scale-v1", Objects: 12, Windows: 34, Duration: 1500 * time.Microsecond}
	cases := []struct {
		name     string
		cancel   bool
		report   *store.EmbeddingPrewarmReport
		err      error
		wantSkip string
		wantDone bool
	}{
		{name: "取消后不记账", cancel: true, report: loaded},
		{name: "预热失败", err: errors.New("读取向量失败"), wantSkip: "读取向量失败"},
		{name: "无已授权索引", report: nil},
		{name: "质量门禁跳过", report: &store.EmbeddingPrewarmReport{ConfigID: "cfg-1", Skipped: "语义检索未通过质量准入并开启；不预热向量矩阵。"}, wantSkip: "语义检索未通过质量准入并开启；不预热向量矩阵。"},
		{name: "预热成功", report: loaded, wantDone: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			log := &prewarmLog{}
			reportKnowledgePrewarm(ctx, func(context.Context) (*store.EmbeddingPrewarmReport, error) {
				return tc.report, tc.err
			}, log.logf)

			if tc.wantSkip == "" && !tc.wantDone {
				if len(log.lines) != 0 {
					t.Fatalf("静默结局不应写日志: %q", log.lines)
				}
				return
			}
			if len(log.lines) != 1 {
				t.Fatalf("应只写一行账目，实得 %q", log.lines)
			}
			line := log.lines[0]
			if tc.wantDone {
				for _, want := range []string{"语义索引预热完成", "窗口=34", "对象=12", "编码=int8-per-vector-scale-v1", "用时=2ms"} {
					if !strings.Contains(line, want) {
						t.Fatalf("成功账目缺少 %q: %s", want, line)
					}
				}
				return
			}
			if !strings.Contains(line, "语义索引预热跳过") || !strings.Contains(line, tc.wantSkip) {
				t.Fatalf("跳过账目应写明原因 %q: %s", tc.wantSkip, line)
			}
			if strings.Contains(line, "预热完成") {
				t.Fatalf("跳过不应记成完成: %s", line)
			}
		})
	}
}

// TestRunPeriodicCleanup_CleanupErrorKeepsRunning 验证单次清理失败只记日志，
// 不终止循环：错误后仍按间隔继续清理。
func TestRunPeriodicCleanup_CleanupErrorKeepsRunning(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	calls := make(chan int, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		n := 0
		runPeriodicCleanup(ctx, 10*time.Millisecond, func(context.Context) error {
			n++
			calls <- n
			return errors.New("清理失败（模拟）")
		})
	}()

	for i := 1; i <= 2; i++ {
		select {
		case got := <-calls:
			if got != i {
				t.Fatalf("第 %d 次清理时计数为 %d", i, got)
			}
		case <-time.After(cleanupTimeout):
			t.Fatalf("第 %d 次清理未执行，错误应不终止循环", i)
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(cleanupTimeout):
		t.Fatal("ctx 取消后清理循环应退出")
	}
}
