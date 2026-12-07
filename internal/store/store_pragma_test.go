package store

import (
	"path/filepath"
	"testing"
)

// TestOpenAppliesConnectionPragmas 固化 Open 经 DSN 下发的连接级设置：WAL、NORMAL 同步、
// 内存临时结构与 32MB 页缓存（对池内每个连接生效，而不是只在首个连接上 Exec 一次）。
func TestOpenAppliesConnectionPragmas(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "pragmas.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for pragma, want := range map[string]int{"synchronous": 1, "temp_store": 2, "cache_size": -32000, "foreign_keys": 1} {
		var got int
		if err := s.DB.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
			t.Errorf("PRAGMA %s = %d（期望 %d）：%v", pragma, got, want, err)
		}
	}
	var journalMode string
	if err := s.DB.QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil || journalMode != "wal" {
		t.Errorf("journal_mode = %q（期望 wal）：%v", journalMode, err)
	}
}
