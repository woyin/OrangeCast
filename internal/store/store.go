// Package store 是项目的持久层：SQLite 数据库、迁移系统与全部仓储。
//
// Open 打开数据库并执行有序迁移（migrate.go），含破坏性迁移前的单 Owner 守卫与
// 一致性备份（ADR-0010）。各领域仓储按文件拆分：podcasts/keypoints/narrations/
// annotations/jobs/evidence/study_sessions 等；search_index 为 FTS5 分段级全文索引。
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"os"
	"sync"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

// Store 封装 SQLite 数据库句柄与全部仓储方法。
//
// 该包是项目的持久层入口：迁移系统（migrate.go）、各领域仓储（podcasts/keypoints/
// narrations/...）、FTS5 全文索引、备份一致性快照都集中在此。所有方法都基于单个
// *sql.DB（Open 设置 MaxOpenConns=1 以匹配 SQLite 单写者模型）。
type Store struct {
	DB                  *sql.DB
	embeddingMatrixMu   sync.Mutex
	embeddingMatrix     *knowledgeEmbeddingMatrix
	embeddingMatrixLoad *embeddingMatrixLoad
}

// OpenReadOnly 以只读方式打开已有数据库：不设 WAL、不做迁移、不做迁移前备份，任何写入都会失败。
// 供旁路进程（如 MCP 服务）读取正在被主服务使用的库；库不存在时报错而不是新建。
func OpenReadOnly(path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("数据库不存在: %w", err)
	}
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(5000)", path))
	if err != nil {
		return nil, fmt.Errorf("打开数据库: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("打开数据库: %w", err)
	}
	return &Store{DB: db}, nil
}

// Open 打开数据库并执行有序迁移。
//
// 迁移由 internal/store/migrate.go 的 Migrate 驱动：
//   - 全新库：建立 schema_migrations 并按序应用所有迁移。
//   - v0.1.0 旧库：CREATE IF NOT EXISTS 的 baseline 迁移幂等空跑，随后登记为 version=1，
//     历史数据保持不变。
//   - 破坏性迁移（0002 移除 user_id）前：若数据库已有数据，先生成一致性备份；
//     并校验 users 数量——超过 1 个时拒绝迁移（ErrMultipleUsers），要求显式选择 Owner。
//
// schemaSQL 仍保留以兼容历史测试与外部脚本；正式 schema 演进由 migrations/ 目录承载。
func Open(path string) (*Store, error) {
	// busy_timeout 避免写锁竞争时立即报错；foreign_keys 开启级联。
	// synchronous=NORMAL：WAL 下每次提交不再 fsync（进程崩溃不丢已提交事务，仅断电可能回滚最近的提交）。
	// temp_store 与 cache_size 让临时结构和页缓存（32MB）常驻内存。DSN 里的 pragma 对池内每个连接生效。
	dsn := fmt.Sprintf("%s?_pragma=busy_timeout(5000)&_pragma=foreign_keys(on)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-32000)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开数据库: %w", err)
	}
	// SQLite 单写者，连接池设为 1 避免写冲突；读多写少可用 WAL 进一步优化。
	db.SetMaxOpenConns(1)

	// WAL 模式提升并发读性能（先于迁移设置，便于一致性备份快照）。
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("设置 WAL: %w", err)
	}
	ctx := context.Background()
	if err := preMigrationSafety(ctx, db, path); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := Migrate(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("执行迁移: %w", err)
	}
	return &Store{DB: db}, nil
}

// preMigrationSafety 在破坏性迁移前执行安全网：单 Owner 守卫 + 一致性备份。
// 仅当存在待应用的破坏性迁移（0002）时触发；全新库或已迁移库直接跳过。
func preMigrationSafety(ctx context.Context, db *sql.DB, dbPath string) error {
	pending, err := hasPendingDestructiveMigration(ctx, db)
	if err != nil {
		return fmt.Errorf("检查待迁移状态: %w", err)
	}
	if !pending {
		return nil
	}
	// 单 Owner 守卫：多个用户时拒绝自动迁移，要求显式选择。
	if err := RequireSafeForSingleOwner(ctx, db); err != nil {
		return err
	}
	// 非全新库（已有用户）才生成备份，避免空库浪费。
	if users, _ := CountUsers(ctx, db); users >= 1 {
		backupPath := dbPath + ".pre-single-owner.bak"
		if err := ConsistencyBackup(ctx, db, backupPath); err != nil {
			// 备份失败不阻断迁移本身，但明确告警；迁移仍可重试。
			fmt.Fprintf(os.Stderr, "warn: 破坏性迁移前备份失败（%s）：已继续迁移，建议手动备份\n", err)
		}
	}
	return nil
}

// Close 关闭数据库。
func (s *Store) Close() error {
	return s.DB.Close()
}
