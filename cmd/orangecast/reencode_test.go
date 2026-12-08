package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/woyin/orangecast/internal/config"
	"github.com/woyin/orangecast/internal/store"
	"github.com/woyin/orangecast/internal/testdb"
)

// reencodeDimensions 是临时库里向量行的维度：转换逻辑与维度无关，取小值即可。
const reencodeDimensions = 8

// reencodeRow 是一条写入临时库的向量行：key 为检索文档键，payload 为向量列载荷。
type reencodeRow struct {
	key     string
	payload []byte
}

// legacyVectorPayload 按旧布局（float32 小端分量）冻结一个向量：basis 分量置 scale，其余为 0。
// scale=1 得到合法单位向量；scale=2 得到范数为 4 的非法行，用于覆盖损坏行计数。
func legacyVectorPayload(basis int, scale float32) []byte {
	blob := make([]byte, reencodeDimensions*4)
	binary.LittleEndian.PutUint32(blob[basis*4:], math.Float32bits(scale))
	return blob
}

// reencodeFixture 在临时库里写入旧布局行，返回指向该库的配置。
// 直接写表：本命令只读写 knowledge_embedding_vectors，测试无需构造完整检索索引。
func reencodeFixture(t *testing.T, rows []reencodeRow) *config.Config {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{DBPath: filepath.Join(dir, "cloudwisepod.db"), DataDir: dir}
	s, err := testdb.Open(cfg.DBPath, "../../internal/store/migrations", store.Open)
	if err != nil {
		t.Fatalf("打开测试 DB: %v", err)
	}
	defer s.Close()
	tx, err := s.DB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO knowledge_embedding_configs(id,connection_id,provider,model,dimensions,unit)VALUES('cfg-reencode','conn-reencode','embedding-test','model-test',?,'input_tokens')`, reencodeDimensions); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if _, err = tx.Exec(`INSERT INTO knowledge_search_docs(key,kind,object_id,source_type,source_id,revision,title,body,created_at,updated_at)VALUES(?,'document','obj-reencode','document','obj-reencode',1,'固定来源','记忆练习的条件','2026-10-01','2026-10-01')`, row.key); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(`INSERT INTO knowledge_embedding_vectors(config_id,doc_key,window_no,revision,content_hash,dimensions,vector)VALUES('cfg-reencode',?,0,1,'synthetic',?,?)`, row.key, reencodeDimensions, row.payload); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// storedPayload 读取一条向量行当前载荷。
func storedPayload(t *testing.T, cfg *config.Config, key string) []byte {
	t.Helper()
	s, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatalf("打开测试 DB: %v", err)
	}
	defer s.Close()
	var blob []byte
	if err = s.DB.QueryRow(`SELECT vector FROM knowledge_embedding_vectors WHERE doc_key=?`, key).Scan(&blob); err != nil {
		t.Fatalf("读取 %s 载荷: %v", key, err)
	}
	return blob
}

// assertSummaryContains 断言账目含全部片段，一次看清缺哪项。
func assertSummaryContains(t *testing.T, summary string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(summary, want) {
			t.Fatalf("账目缺少 %q: %s", want, summary)
		}
	}
}

// TestParseReencodeArgs 验证参数解析：默认有界批量，非法批量与位置参数都被拒绝。
func TestParseReencodeArgs(t *testing.T) {
	opts, err := parseReencodeArgs(nil)
	if err != nil || opts.limit != defaultReencodeLimit {
		t.Fatalf("默认参数应为 limit=%d: %+v %v", defaultReencodeLimit, opts, err)
	}
	if opts, err = parseReencodeArgs([]string{"--limit", "7"}); err != nil || opts.limit != 7 {
		t.Fatalf("--limit 7 应生效: %+v %v", opts, err)
	}
	for _, args := range [][]string{{"--limit", "0"}, {"--limit", "-3"}, {"--bogus"}, {"extra"}} {
		if _, err = parseReencodeArgs(args); err == nil {
			t.Errorf("参数 %v 应报错", args)
		}
	}
}

// TestFormatReencodeSummary 验证账目文案：剩余行给出再次执行的命令，非法行单独提示。
func TestFormatReencodeSummary(t *testing.T) {
	summary := formatReencodeSummary(store.LegacyVectorReencodeReport{Scanned: 3, Reencoded: 3}, 2, 1500*time.Microsecond)
	assertSummaryContains(t, summary, "本批扫描 3 条", "转换 3 条", "剩余待转换 2 条", "非法/跳过 0 条", "用时 1.5ms", "可再次执行：orangecast reencode-embeddings")
	if strings.Contains(summary, "非法行未转换") {
		t.Fatalf("无非法行时不应提示非法行: %s", summary)
	}

	summary = formatReencodeSummary(store.LegacyVectorReencodeReport{Scanned: 1, Invalid: 1}, 0, time.Millisecond)
	assertSummaryContains(t, summary, "转换 0 条", "剩余待转换 0 条", "非法/跳过 1 条", "1 条非法行未转换（保持原样）")
	if strings.Contains(summary, "可再次执行") {
		t.Fatalf("剩余为 0 时不应提示再次执行: %s", summary)
	}
}

// TestReencodeCoreConvertsInBoundedBatches 验证分批转换：每批只处理 limit 条、
// 已转换行不再被扫描、非法行保持原样并计入跳过量、重复执行幂等。
func TestReencodeCoreConvertsInBoundedBatches(t *testing.T) {
	rows := make([]reencodeRow, 0, 6)
	for i := 0; i < 5; i++ {
		rows = append(rows, reencodeRow{key: fmt.Sprintf("legacy:%02d", i), payload: legacyVectorPayload(i, 1)})
	}
	corrupt := legacyVectorPayload(0, 2)
	rows = append(rows, reencodeRow{key: "legacy:bad", payload: corrupt})
	cfg := reencodeFixture(t, rows)

	// 第一批：limit 有界，5 条合法行只转换 3 条。
	summary, err := reencodeCore(cfg, reencodeOptions{limit: 3})
	if err != nil {
		t.Fatalf("第一批: %v", err)
	}
	assertSummaryContains(t, summary, "本批扫描 3 条", "转换 3 条", "剩余待转换 3 条", "非法/跳过 0 条", "可再次执行：orangecast reencode-embeddings")

	// 第二批：已转换行不再匹配旧布局，只剩 2 条合法行与 1 条非法行。
	summary, err = reencodeCore(cfg, reencodeOptions{limit: 3})
	if err != nil {
		t.Fatalf("第二批: %v", err)
	}
	assertSummaryContains(t, summary, "本批扫描 3 条", "转换 2 条", "剩余待转换 1 条", "非法/跳过 1 条", "1 条非法行未转换")

	// 第三批：只剩非法行，不再转换但如实计数。
	summary, err = reencodeCore(cfg, reencodeOptions{limit: 3})
	if err != nil {
		t.Fatalf("第三批: %v", err)
	}
	assertSummaryContains(t, summary, "本批扫描 1 条", "转换 0 条", "剩余待转换 1 条", "非法/跳过 1 条")
	converted := storedPayload(t, cfg, "legacy:00")

	// 重复执行幂等：不再改写任何行。
	summary, err = reencodeCore(cfg, reencodeOptions{limit: 3})
	if err != nil {
		t.Fatalf("重复执行: %v", err)
	}
	assertSummaryContains(t, summary, "本批扫描 1 条", "转换 0 条", "非法/跳过 1 条")
	if got := storedPayload(t, cfg, "legacy:00"); !bytes.Equal(got, converted) {
		t.Fatal("重复执行改写了已转换行")
	}

	for i := 0; i < 5; i++ {
		key := fmt.Sprintf("legacy:%02d", i)
		blob := storedPayload(t, cfg, key)
		if len(blob) == reencodeDimensions*4 || !strings.HasPrefix(string(blob), "OCV1") {
			t.Fatalf("%s 未改写为紧凑载荷: len=%d", key, len(blob))
		}
	}
	if blob := storedPayload(t, cfg, "legacy:bad"); !bytes.Equal(blob, corrupt) {
		t.Fatal("非法行被改写")
	}
}

// TestReencodeCoreReportsCompletion 验证全部转换后剩余为 0，且不再提示再次执行。
func TestReencodeCoreReportsCompletion(t *testing.T) {
	cfg := reencodeFixture(t, []reencodeRow{
		{key: "legacy:00", payload: legacyVectorPayload(0, 1)},
		{key: "legacy:01", payload: legacyVectorPayload(1, 1)},
	})
	summary, err := reencodeCore(cfg, reencodeOptions{limit: 10})
	if err != nil {
		t.Fatalf("转换: %v", err)
	}
	assertSummaryContains(t, summary, "本批扫描 2 条", "转换 2 条", "剩余待转换 0 条", "非法/跳过 0 条")
	if strings.Contains(summary, "可再次执行") {
		t.Fatalf("剩余为 0 时不应提示再次执行: %s", summary)
	}
	// 已无旧布局行：再跑一次是空操作。
	summary, err = reencodeCore(cfg, reencodeOptions{limit: 10})
	if err != nil {
		t.Fatalf("重复执行: %v", err)
	}
	assertSummaryContains(t, summary, "本批扫描 0 条", "转换 0 条", "剩余待转换 0 条")
}

// TestReencodeCoreMissingLibrary 验证本地库不存在时报错且不新建库文件，
// 避免在错误目录里建空库后误报"全部已转换"。
func TestReencodeCoreMissingLibrary(t *testing.T) {
	cfg := &config.Config{DBPath: filepath.Join(t.TempDir(), "cloudwisepod.db"), DataDir: t.TempDir()}
	if _, err := reencodeCore(cfg, reencodeOptions{limit: 1}); err == nil || !strings.Contains(err.Error(), "本地库不存在") {
		t.Fatalf("缺库应报错，实际 %v", err)
	}
	if _, err := os.Stat(cfg.DBPath); err == nil {
		t.Fatal("维护命令不应新建空库")
	}
}

// TestReencodeCoreOpenError 验证库文件存在但无法打开时报错，而不是静默成功。
func TestReencodeCoreOpenError(t *testing.T) {
	cfg := &config.Config{DBPath: filepath.Join(t.TempDir(), "cloudwisepod.db"), DataDir: t.TempDir()}
	if err := os.WriteFile(cfg.DBPath, []byte("not a sqlite database"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := reencodeCore(cfg, reencodeOptions{limit: 1}); err == nil || !strings.Contains(err.Error(), "打开数据库") {
		t.Fatalf("库不可打开应报错，实际 %v", err)
	}
}

// TestReencodeCoreConvertError 验证转换失败时报错（向量表缺失）。
func TestReencodeCoreConvertError(t *testing.T) {
	cfg := reencodeFixture(t, []reencodeRow{{key: "legacy:00", payload: legacyVectorPayload(0, 1)}})
	s, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(`DROP TABLE knowledge_embedding_vectors`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err = reencodeCore(cfg, reencodeOptions{limit: 1}); err == nil || !strings.Contains(err.Error(), "重编码失败") {
		t.Fatalf("转换失败应报错，实际 %v", err)
	}
}

// TestRemainingLegacySemanticRowsClosedDB 验证统计查询失败时错误向上返回。
func TestRemainingLegacySemanticRowsClosedDB(t *testing.T) {
	s, err := testdb.Open(filepath.Join(t.TempDir(), "cloudwisepod.db"), "../../internal/store/migrations", store.Open)
	if err != nil {
		t.Fatal(err)
	}
	db := s.DB
	s.Close()
	if _, err = remainingLegacySemanticRows(context.Background(), db); err == nil {
		t.Fatal("关闭的库应返回错误")
	}
}

// TestRunReencode_BadArgsExits 验证参数非法时退出码 2 且打印用法。
func TestRunReencode_BadArgsExits(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=TestRunReencode_BadArgsExits")
		cmd.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 2 {
			t.Fatalf("参数非法应退出码 2，实际 %v", err)
		}
		if !strings.Contains(stderr.String(), "用法") {
			t.Errorf("stderr 应打印用法，实际 %q", stderr.String())
		}
		return
	}
	runReencode([]string{"--limit", "0"})
}

// TestRunReencode_ConfigErrorExits 验证配置错误时退出码 1。
func TestRunReencode_ConfigErrorExits(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=TestRunReencode_ConfigErrorExits")
		cmd.Env = append(os.Environ(),
			"GO_WANT_HELPER_PROCESS=1",
			"SESSION_SECRET=", // 空 → config.Load 报错
			"DATA_DIR="+t.TempDir(),
		)
		err := cmd.Run()
		if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 1 {
			t.Fatalf("配置错误应退出码 1，实际 %v", err)
		}
		return
	}
	runReencode(nil)
}

// TestRunReencode_FailureExits 验证转换失败时退出码 1。
func TestRunReencode_FailureExits(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		dir := t.TempDir()
		broken := filepath.Join(dir, "broken.db")
		if err := os.WriteFile(broken, []byte("not a sqlite database"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=TestRunReencode_FailureExits")
		cmd.Env = append(os.Environ(),
			"GO_WANT_HELPER_PROCESS=1",
			"SESSION_SECRET=test-secret",
			"DATA_DIR="+filepath.Join(dir, "data"),
			"DB_PATH="+broken,
		)
		err := cmd.Run()
		if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 1 {
			t.Fatalf("转换失败应退出码 1，实际 %v", err)
		}
		return
	}
	runReencode(nil)
}

// TestMainDispatchesReencodeEmbeddings 验证 main 分发 reencode-embeddings，
// 走真实配置路径打开本地库并打印账目。
func TestMainDispatchesReencodeEmbeddings(t *testing.T) {
	cfg := reencodeFixture(t, []reencodeRow{
		{key: "legacy:00", payload: legacyVectorPayload(0, 1)},
		{key: "legacy:01", payload: legacyVectorPayload(1, 1)},
		{key: "legacy:bad", payload: legacyVectorPayload(0, 2)},
	})
	t.Setenv("DATA_DIR", cfg.DataDir)
	t.Setenv("SESSION_SECRET", "test-session-secret")
	outPath := filepath.Join(t.TempDir(), "out")
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	oldArgs, oldOut := os.Args, os.Stdout
	t.Cleanup(func() { os.Args, os.Stdout = oldArgs, oldOut; out.Close() })
	os.Args = []string{"orangecast", "reencode-embeddings", "--limit", "1"}
	os.Stdout = out
	main()
	os.Stdout = oldOut

	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	assertSummaryContains(t, string(got), "本批扫描 1 条", "转换 1 条", "剩余待转换 2 条", "非法/跳过 0 条")
	if blob := storedPayload(t, cfg, "legacy:00"); !strings.HasPrefix(string(blob), "OCV1") {
		t.Fatalf("命令未改写旧布局行: len=%d", len(blob))
	}
}
