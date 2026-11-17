package main

import (
	"context"
	"errors"
	"testing"
	"time"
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
