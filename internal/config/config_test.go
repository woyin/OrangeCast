package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad_MissingSessionSecret(t *testing.T) {
	os.Unsetenv("SESSION_SECRET")
	_, err := Load()
	if err == nil {
		t.Fatal("缺少 SESSION_SECRET 应返回错误")
	}
}

func TestLoad_Defaults(t *testing.T) {
	os.Setenv("SESSION_SECRET", "test-secret")
	defer os.Unsetenv("SESSION_SECRET")
	os.Unsetenv("PORT")
	os.Unsetenv("DATA_DIR")
	os.Unsetenv("PUBLIC_URL")

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != "8080" {
		t.Errorf("Port 默认应为 8080，实际 %s", c.Port)
	}
	if c.DataDir == "" {
		t.Error("DataDir 不应为空")
	}
	if c.DBPath == "" {
		t.Error("DBPath 不应为空")
	}
	if c.EvidenceDir == "" {
		t.Error("EvidenceDir 不应为空")
	}
	if c.BackupDir == "" {
		t.Error("BackupDir 不应为空")
	}
	// DBPath 应在 DataDir 下
	if !filepath.IsAbs(c.DBPath) && c.DataDir != "" {
		expectedDB := filepath.Join(c.DataDir, "cloudwisepod.db")
		if c.DBPath != expectedDB {
			t.Errorf("DBPath 默认应为 %s，实际 %s", expectedDB, c.DBPath)
		}
	}
}

func TestLoad_PublicSchemeIsHTTPS(t *testing.T) {
	os.Setenv("SESSION_SECRET", "test-secret")
	defer os.Unsetenv("SESSION_SECRET")

	os.Setenv("PUBLIC_URL", "https://cwp.example.com")
	c, _ := Load()
	if !c.PublicSchemeIsHTTPS() {
		t.Error("https URL 应返回 true")
	}

	os.Setenv("PUBLIC_URL", "http://localhost:8080")
	c, _ = Load()
	if c.PublicSchemeIsHTTPS() {
		t.Error("http URL 应返回 false")
	}
	os.Unsetenv("PUBLIC_URL")
}

func TestLoad_TrustedProxies(t *testing.T) {
	os.Setenv("SESSION_SECRET", "test-secret")
	defer os.Unsetenv("SESSION_SECRET")

	os.Setenv("TRUSTED_PROXIES", "127.0.0.1/32, 10.0.0.0/8")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.TrustedProxies) != 2 {
		t.Errorf("应解析 2 个 CIDR，实际 %d", len(c.TrustedProxies))
	}
	os.Unsetenv("TRUSTED_PROXIES")
}

func TestLoad_TrustedProxies_Invalid(t *testing.T) {
	os.Setenv("SESSION_SECRET", "test-secret")
	defer os.Unsetenv("SESSION_SECRET")

	os.Setenv("TRUSTED_PROXIES", "not-a-cidr")
	_, err := Load()
	if err == nil {
		t.Fatal("非法 CIDR 应返回错误")
	}
	os.Unsetenv("TRUSTED_PROXIES")
}

func TestLoad_TrustedProxies_EmptyParts(t *testing.T) {
	os.Setenv("SESSION_SECRET", "test-secret")
	defer os.Unsetenv("SESSION_SECRET")

	// 空字符串部分被跳过（continue），有效部分仍解析
	os.Setenv("TRUSTED_PROXIES", "127.0.0.1/32, , 10.0.0.0/8")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.TrustedProxies) != 2 {
		t.Errorf("空部分应被跳过，应解析 2 个 CIDR，实际 %d", len(c.TrustedProxies))
	}
	os.Unsetenv("TRUSTED_PROXIES")
}

func TestEnsureDirs(t *testing.T) {
	dir := t.TempDir()
	c := &Config{
		DataDir:      filepath.Join(dir, "data"),
		EvidenceDir:  filepath.Join(dir, "data/evidence"),
		TempDir:      filepath.Join(dir, "data/tmp"),
		BackupDir:    filepath.Join(dir, "data/backups"),
		NarrationDir: filepath.Join(dir, "data/narrations"),
	}
	if err := c.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{c.DataDir, c.EvidenceDir, c.TempDir, c.BackupDir, c.NarrationDir} {
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			t.Errorf("目录 %s 未创建", d)
		}
	}
}

// TestEnsureDirs_Error 验证目录创建失败时报错。
func TestEnsureDirs_Error(t *testing.T) {
	dir := t.TempDir()
	// 用文件占用父目录 → MkdirAll 失败
	blocker := filepath.Join(dir, "block")
	os.WriteFile(blocker, []byte("x"), 0o644)
	c := &Config{DataDir: filepath.Join(blocker, "data")}
	if err := c.EnsureDirs(); err == nil {
		t.Fatal("目录不可创建应报错")
	}
}

// TestLoad_TTSConfig 验证 Gemini TTS 配置解析与默认值（TTS_MODEL / TTS_API_KEY 等）。
func TestLoad_TTSConfig(t *testing.T) {
	os.Setenv("SESSION_SECRET", "test-secret")
	defer os.Unsetenv("SESSION_SECRET")
	// 默认：无凭证即不可用；音色 Kore、120s 超时、单次 600 字、每来源 1 次调用。
	t.Setenv("TTS_MODEL", "")
	t.Setenv("TTS_API_KEY", "")
	t.Setenv("TTS_VOICE", "")
	t.Setenv("TTS_STYLE", "")
	t.Setenv("TTS_BASE_URL", "")
	os.Unsetenv("TTS_TIMEOUT_SECONDS")
	os.Unsetenv("TTS_MAX_CHARS")
	os.Unsetenv("TTS_MAX_CALLS_PER_SOURCE")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.TTSModel != "" || c.TTSAPIKey != "" || c.TTSVoice != "Kore" || c.TTSTimeoutSeconds != 120 || c.TTSMaxChars != 600 || c.TTSCallsPerSource != 1 {
		t.Fatalf("默认值不符: %+v", c)
	}
	if !strings.HasPrefix(c.TTSBaseURL, "https://generativelanguage.googleapis.com") {
		t.Fatalf("默认端点不符: %q", c.TTSBaseURL)
	}
	// 显式配置。
	t.Setenv("TTS_MODEL", "gemini-3.8-flash-lite-tts")
	t.Setenv("TTS_API_KEY", "test-key")
	t.Setenv("TTS_VOICE", "Puck")
	t.Setenv("TTS_STYLE", "calm and informative")
	t.Setenv("TTS_BASE_URL", "https://example.test/")
	t.Setenv("TTS_TIMEOUT_SECONDS", "30")
	t.Setenv("TTS_MAX_CHARS", "300")
	t.Setenv("TTS_MAX_CALLS_PER_SOURCE", "2")
	c2, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c2.TTSModel != "gemini-3.8-flash-lite-tts" || c2.TTSAPIKey != "test-key" || c2.TTSVoice != "Puck" ||
		c2.TTSStyle != "calm and informative" || c2.TTSBaseURL != "https://example.test" ||
		c2.TTSTimeoutSeconds != 30 || c2.TTSMaxChars != 300 || c2.TTSCallsPerSource != 2 {
		t.Fatalf("显式配置不符: %+v", c2)
	}
	// 非法数值回退默认，不静默归零。
	t.Setenv("TTS_TIMEOUT_SECONDS", "not-a-number")
	t.Setenv("TTS_MAX_CHARS", "0")
	t.Setenv("TTS_MAX_CALLS_PER_SOURCE", "-3")
	c3, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c3.TTSTimeoutSeconds != 120 || c3.TTSMaxChars != 600 || c3.TTSCallsPerSource != 1 {
		t.Fatalf("非法数值应回退默认: %+v", c3)
	}
}

func TestQuestionStudyProviderModelFallback(t *testing.T) {
	for _, item := range []struct{ generation, review, baseReview, wantGeneration, wantReview string }{{"", "", "", "base", "base"}, {"", "", "base-review", "base", "base-review"}, {"generation", "review", "base-review", "generation", "review"}} {
		t.Setenv("SESSION_SECRET", "test-secret")
		t.Setenv("POD_MODEL", "base")
		t.Setenv("POD_BASE_URL", "https://pod.example/v1")
		t.Setenv("POD_API_KEY", "test-only")
		t.Setenv("POD_REVIEW_MODEL", item.baseReview)
		t.Setenv("POD_QUESTION_STUDY_MODEL", item.generation)
		t.Setenv("POD_QUESTION_STUDY_REVIEW_MODEL", item.review)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		generation, review := cfg.QuestionStudyModels()
		if generation != item.wantGeneration || review != item.wantReview {
			t.Fatal(generation, review)
		}
	}
}

// 外部笔记同步配置在启动时校验：Obsidian 目录必须绝对，Notion 凭证必须成组。
func TestLoad_NoteExportValidation(t *testing.T) {
	t.Setenv("SESSION_SECRET", "test-secret")
	t.Setenv("OBSIDIAN_EXPORT_DIR", "./relative-vault")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "绝对路径") {
		t.Fatalf("相对 Obsidian 目录应报错：%v", err)
	}
	t.Setenv("OBSIDIAN_EXPORT_DIR", filepath.Join(t.TempDir(), "vault"))
	if _, err := Load(); err != nil {
		t.Fatalf("绝对路径应通过：%v", err)
	}
	t.Setenv("OBSIDIAN_EXPORT_DIR", "")
	t.Setenv("NOTION_TOKEN", "only-token")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "NOTION_DATABASE_ID") {
		t.Fatalf("Notion 半配置应报错：%v", err)
	}
	t.Setenv("NOTION_DATABASE_ID", "db")
	if _, err := Load(); err != nil {
		t.Fatalf("成组配置应通过：%v", err)
	}
}
