package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"github.com/woyin/orangecast/internal/config"
	"github.com/woyin/orangecast/internal/store"
)

// defaultReencodeLimit 是单批默认上限：一次调用只转换一批，不自动循环整库。
const defaultReencodeLimit = 500

// reencodeOptions reencode-embeddings 子命令参数。
type reencodeOptions struct {
	limit int // 单批转换上限，必须为正整数
}

// runReencode orangecast reencode-embeddings [--limit N]
// 把本地库里的旧 float32 语义向量按批改写为紧凑载荷。该命令只在操作者显式运行时
// 打开配置指向的本地库：不随 serve 自动执行，不访问网络、不调用 embedding 服务、
// 不使用任何 API key；一次只处理一批，重复执行即可续跑到剩余为 0。
func runReencode(args []string) {
	opts, err := parseReencodeArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "用法：orangecast reencode-embeddings [--limit 500]")
		os.Exit(2)
	}
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("配置错误: %v", err)
	}
	summary, err := reencodeCore(cfg, opts)
	if err != nil {
		log.Fatalf("%v", err)
	}
	fmt.Println(summary)
}

// parseReencodeArgs 解析 reencode-embeddings 参数。limit 必须为正整数：
// 非法批量上限直接报错，而不是退化成无限批。
func parseReencodeArgs(args []string) (reencodeOptions, error) {
	opts := reencodeOptions{limit: defaultReencodeLimit}
	fs := flag.NewFlagSet("reencode-embeddings", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.IntVar(&opts.limit, "limit", defaultReencodeLimit, "单批转换上限（默认 500）")
	if err := fs.Parse(args); err != nil {
		return reencodeOptions{}, err
	}
	if fs.NArg() > 0 {
		return reencodeOptions{}, fmt.Errorf("不接受位置参数 %q", fs.Arg(0))
	}
	if opts.limit < 1 {
		return reencodeOptions{}, errors.New("--limit 必须为正整数")
	}
	return opts, nil
}

// reencodeCore 执行一次有界转换（可测试，不调用 os.Exit）。
// 返回人读账目：本批扫描/转换、剩余待转换、非法/跳过与用时。
func reencodeCore(cfg *config.Config, opts reencodeOptions) (string, error) {
	// 维护命令不新建库：库不存在时报清楚，避免在错误目录里建空库后误报"全部已转换"。
	if _, err := os.Stat(cfg.DBPath); err != nil {
		return "", fmt.Errorf("本地库不存在：%s（先运行 orangecast serve 初始化库，或检查 DATA_DIR/DB_PATH）: %w", cfg.DBPath, err)
	}
	s, err := store.Open(cfg.DBPath)
	if err != nil {
		return "", fmt.Errorf("打开数据库: %w", err)
	}
	defer s.Close()
	ctx := context.Background()
	start := time.Now()
	report, err := s.ReencodeLegacySemanticVectors(ctx, opts.limit)
	elapsed := time.Since(start)
	if err != nil {
		return "", fmt.Errorf("重编码失败: %w", err)
	}
	remaining, err := remainingLegacySemanticRows(ctx, s.DB)
	if err != nil {
		return "", fmt.Errorf("统计剩余待转换条数失败: %w", err)
	}
	return formatReencodeSummary(report, remaining, elapsed), nil
}

// legacySemanticRowQuery 与 store.ReencodeLegacySemanticVectors 的选行谓词一致：
// 向量列长度等于 dimensions*4 说明该行仍是旧 float32 载荷。这里只做只读统计，
// 不改写任何行；谓词若在 store 侧变化，本命令的剩余条数须同步调整。
const legacySemanticRowQuery = `SELECT COUNT(*) FROM knowledge_embedding_vectors WHERE length(vector)=dimensions*4`

// remainingLegacySemanticRows 统计仍使用旧布局的行数（含无法转换的非法行）。
func remainingLegacySemanticRows(ctx context.Context, db *sql.DB) (int, error) {
	var remaining int
	if err := db.QueryRowContext(ctx, legacySemanticRowQuery).Scan(&remaining); err != nil {
		return 0, err
	}
	return remaining, nil
}

// formatReencodeSummary 渲染一次批处理账目（纯函数）。
// 仍有剩余时给出可再次执行的命令；有非法行时单独提示，避免操作者误以为已全部完成。
func formatReencodeSummary(report store.LegacyVectorReencodeReport, remaining int, elapsed time.Duration) string {
	summary := fmt.Sprintf("语义向量重编码完成：本批扫描 %d 条，转换 %d 条，剩余待转换 %d 条，非法/跳过 %d 条，用时 %s",
		report.Scanned, report.Reencoded, remaining, report.Invalid, elapsed.Round(time.Microsecond))
	if remaining > 0 {
		summary += "\n仍有待转换行；可再次执行：orangecast reencode-embeddings"
	}
	if report.Invalid > 0 {
		summary += fmt.Sprintf("\n本批有 %d 条非法行未转换（保持原样），请先检查这些向量。", report.Invalid)
	}
	return summary
}
