package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// sameDayRFC3339Past 返回一个“同一天内已经过去”的 RFC3339 时间字符串。
// 用 -2h 构造；若当前 UTC 小时 < 2 会跨到前一天，此时退化为当天零点，
// 保证日期部分与 datetime('now') 相同，从而暴露同一天内的字符串比较问题。
func sameDayRFC3339Past(t *testing.T) string {
	t.Helper()
	now := time.Now().UTC()
	past := now.Add(-2 * time.Hour)
	if past.Year() != now.Year() || past.YearDay() != now.YearDay() {
		t.Logf("UTC 当前小时 < 2（%02d），改用当天零点作为过期时间", now.Hour())
		past = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	}
	return past.Format(time.RFC3339)
}

// TestGetSessionByToken_SameDayExpired 验证同一天内已过期的 RFC3339 会话被拒绝。
// 修复前 expires_at 直接与 datetime('now') 做字符串比较：'T'(0x54) 大于 ' '(0x20)，
// 当天已过期的会话仍被判为有效。修复后应返回 ErrNotFound。
func TestGetSessionByToken_SameDayExpired(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	u := seedUser(t, s, "a@b.com")
	expiresAt := sameDayRFC3339Past(t)
	token, err := s.CreateSession(ctx, u.ID, expiresAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSessionByToken(ctx, token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("同一天已过期的会话应返回 ErrNotFound（expires_at=%s），实际 err=%v", expiresAt, err)
	}
}

// TestGetSessionByToken_FutureRFC3339Valid 验证未来的 RFC3339 会话仍然有效。
func TestGetSessionByToken_FutureRFC3339Valid(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	u := seedUser(t, s, "a@b.com")
	expiresAt := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	token, err := s.CreateSession(ctx, u.ID, expiresAt)
	if err != nil {
		t.Fatal(err)
	}
	userID, err := s.GetSessionByToken(ctx, token)
	if err != nil {
		t.Fatalf("未过期会话应能查到（expires_at=%s）: %v", expiresAt, err)
	}
	if userID != u.ID {
		t.Errorf("应返回 userID=%s，实际 %s", u.ID, userID)
	}
}

// TestDeleteExpiredSessions_Formats 验证清理同时兼容 RFC3339 与 'YYYY-MM-DD HH:MM:SS' 两种写法。
// 同一天内已过期的 RFC3339 行必须被删除；未过期的行（两种格式）必须保留。
func TestDeleteExpiredSessions_Formats(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	u := seedUser(t, s, "a@b.com")

	expiredRFC3339, err := s.CreateSession(ctx, u.ID, sameDayRFC3339Past(t))
	if err != nil {
		t.Fatal(err)
	}
	expiredLegacy, err := s.CreateSession(ctx, u.ID, "2000-01-01 00:00:00")
	if err != nil {
		t.Fatal(err)
	}
	activeRFC3339, err := s.CreateSession(ctx, u.ID, time.Now().UTC().Add(2*time.Hour).Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}
	activeLegacy, err := s.CreateSession(ctx, u.ID, "2099-01-01 00:00:00")
	if err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteExpiredSessions(ctx); err != nil {
		t.Fatalf("DeleteExpiredSessions: %v", err)
	}

	if _, err := s.GetSessionByToken(ctx, expiredRFC3339); !errors.Is(err, ErrNotFound) {
		t.Errorf("当天已过期的 RFC3339 会话应被清理，实际 err=%v", err)
	}
	if _, err := s.GetSessionByToken(ctx, expiredLegacy); !errors.Is(err, ErrNotFound) {
		t.Errorf("已过期的旧格式会话应被清理，实际 err=%v", err)
	}
	if _, err := s.GetSessionByToken(ctx, activeRFC3339); err != nil {
		t.Errorf("未过期的 RFC3339 会话应保留，实际 err=%v", err)
	}
	if _, err := s.GetSessionByToken(ctx, activeLegacy); err != nil {
		t.Errorf("未过期的旧格式会话应保留，实际 err=%v", err)
	}
}
