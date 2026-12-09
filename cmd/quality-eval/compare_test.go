package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/evalset"
	"github.com/woyin/orangecast/internal/provider"
)

func comparisonFixture(t *testing.T, raw string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCompareReportsCurrentQualityEvalShape(t *testing.T) {
	makeReport := func(model string, status string, pass bool, latency int64, cost *float64) string {
		t.Helper()
		report, err := evalset.SummarizeArticleQuality([]evalset.ArticleQualityRun{
			{Model: model, Status: "succeeded", Input: provider.KnowledgeArticleRequest{Stage: "write"}, DurationMillis: latency, EstimatedCost: cost},
			{Model: "reviewer", Status: status, Input: provider.KnowledgeArticleRequest{Stage: "review"}, DurationMillis: 10, EstimatedCost: cost, Output: &provider.KnowledgeArticleResult{Passed: &pass}},
		})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		return comparisonFixture(t, string(raw))
	}
	cost := 2.0
	baseline := makeReport("writer-a", "succeeded", true, 140, &cost)
	candidate := makeReport("writer-b", "failed", true, 90, nil)
	writeOnly := comparisonFixture(t, `{"Runs":[{"Status":"failed","Input":{"stage":"write"}}],"EstimatedCost":0,"UnknownEstimates":1}`)
	got, err := CompareReports([]string{baseline, candidate, writeOnly})
	if err != nil {
		t.Fatal(err)
	}
	want := "| 模型 / 报告 | 审校通过率 | 引用准确率 | 拒答准确率 | 总耗时（ms） | 预估费用（分） |\n" +
		"| --- | ---: | ---: | ---: | ---: | ---: |\n" +
		"| writer-a / reviewer（基线） | 100.00% | — | — | 150.00 | 4.00 |\n" +
		"| writer-b / reviewer | 0.00% (-100.00 个百分点) | — | — | 100.00 (-50.00 ms) | — |\n" +
		"| " + strings.ReplaceAll(writeOnly, "_", "&#95;") + " | — | — | — | 0.00 (-150.00 ms) | — |\n"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRunCompareSummaryMetrics(t *testing.T) {
	paths := []string{
		comparisonFixture(t, `{"model":"base","pass_rate":0.8,"citation_accuracy":0.75,"refusal_accuracy":0.9,"total_latency_ms":100,"estimated_cost":1.5}`),
		comparisonFixture(t, `{"name":"a|b\n<em>","model":"unused","pass_rate":1,"citation_accuracy":0.8,"refusal_accuracy":0,"total_latency_ms":120,"estimated_cost":0}`),
	}
	var stdout, stderr bytes.Buffer
	if code := runCompare(paths, &stdout, &stderr); code != 0 || stderr.Len() > 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr.String())
	}
	want := "| a&#124;b &lt;em&gt; | 100.00% (+20.00 个百分点) | 80.00% (+5.00 个百分点) | 0.00% (-90.00 个百分点) | 120.00 (+20.00 ms) | 0.00 (-1.50 分) |"
	if !strings.Contains(stdout.String(), want) {
		t.Fatalf("missing %q in:\n%s", want, stdout.String())
	}

	file, err := os.Open(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if code := runCompare(paths, file, &stderr); code != 1 || !strings.Contains(stderr.String(), "对比失败") {
		t.Fatalf("write error: code=%d stderr=%q", code, stderr.String())
	}
}

func TestCompareReportsRejectsInvalidInputs(t *testing.T) {
	valid := comparisonFixture(t, `{"model":"base","pass_rate":0}`)
	missing := filepath.Join(t.TempDir(), "missing.json")
	for _, tc := range []struct {
		name    string
		paths   []string
		message string
	}{
		{"one path", []string{valid}, "至少需要两个"},
		{"missing file", []string{valid, missing}, missing},
		{"malformed JSON", []string{valid, comparisonFixture(t, `{`)}, "无效的 JSON"},
		{"wrong metric type", []string{valid, comparisonFixture(t, `{"pass_rate":"high"}`)}, "无效的 JSON"},
		{"unrelated JSON", []string{valid, comparisonFixture(t, `{"Cases":[]}`)}, "不含可比较"},
		{"null JSON", []string{valid, comparisonFixture(t, `null`)}, "不含可比较"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CompareReports(tc.paths)
			if got != "" || err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("table=%q err=%v; expected %q", got, err, tc.message)
			}
			var stdout, stderr bytes.Buffer
			if code := runCompare(tc.paths, &stdout, &stderr); code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.message) {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestMainDispatchesCompare(t *testing.T) {
	path := comparisonFixture(t, `{"model":"runner","pass_rate":1}`)
	output, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	args, stdout := os.Args, os.Stdout
	t.Cleanup(func() { os.Args, os.Stdout = args, stdout })
	os.Args, os.Stdout = []string{"quality-eval", "compare", path, path}, output
	main()
	if _, err := output.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(output)
	if err != nil || !strings.Contains(string(got), "runner（基线）") {
		t.Fatalf("stdout=%q err=%v", got, err)
	}
}
