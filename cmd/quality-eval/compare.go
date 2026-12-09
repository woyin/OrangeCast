package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// comparisonReport reads aggregate metrics and the fields used from quality-eval receipts.
type comparisonReport struct {
	Name             string
	Model            string
	PassRate         *float64 `json:"pass_rate"`
	CitationAccuracy *float64 `json:"citation_accuracy"`
	RefusalAccuracy  *float64 `json:"refusal_accuracy"`
	TotalLatency     *float64 `json:"total_latency_ms"`
	SummaryCost      *float64 `json:"estimated_cost"`
	EstimatedCost    *float64
	UnknownEstimates int
	Runs             []struct {
		Model, Status  string
		DurationMillis int64
		Input          struct{ Stage string }
		Output         struct{ Passed bool }
	}
}

// CompareReports renders evaluation reports in input order as Markdown, using the first report as the baseline.
func CompareReports(paths []string) (string, error) {
	if len(paths) < 2 {
		return "", fmt.Errorf("至少需要两个评估报告路径")
	}
	var table strings.Builder
	table.WriteString("| 模型 / 报告 | 审校通过率 | 引用准确率 | 拒答准确率 | 总耗时（ms） | 预估费用（分） |\n")
	table.WriteString("| --- | ---: | ---: | ---: | ---: | ---: |\n")
	formats := [5]string{"%.2f%%", "%.2f%%", "%.2f%%", "%.2f", "%.2f"}
	deltaFormats := [5]string{"%+.2f 个百分点", "%+.2f 个百分点", "%+.2f 个百分点", "%+.2f ms", "%+.2f 分"}
	var baseline [5]*float64
	for i, path := range paths {
		name, metrics, err := readComparisonReport(path)
		if err != nil {
			return "", fmt.Errorf("评估报告 %q：%w", path, err)
		}
		if i == 0 {
			baseline = metrics
			name += "（基线）"
		}
		fmt.Fprintf(&table, "| %s |", name)
		for j, value := range metrics {
			if value == nil {
				table.WriteString(" — |")
				continue
			}
			scale := 1.0
			if j < 3 {
				scale = 100
			}
			fmt.Fprintf(&table, " "+formats[j], *value*scale)
			if i > 0 && baseline[j] != nil {
				fmt.Fprintf(&table, " ("+deltaFormats[j]+")", (*value-*baseline[j])*scale)
			}
			table.WriteString(" |")
		}
		table.WriteByte('\n')
	}
	return table.String(), nil
}

func readComparisonReport(path string) (string, [5]*float64, error) {
	var metrics [5]*float64
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", metrics, err
	}
	var report comparisonReport
	if err := json.Unmarshal(raw, &report); err != nil {
		return "", metrics, fmt.Errorf("无效的 JSON 报告：%w", err)
	}
	if report.SummaryCost != nil {
		report.EstimatedCost = report.SummaryCost
	}
	if len(report.Runs) > 0 {
		report.includeRuns()
	}
	metrics = [5]*float64{report.PassRate, report.CitationAccuracy, report.RefusalAccuracy, report.TotalLatency, report.EstimatedCost}
	if metrics == [5]*float64{} && len(report.Runs) == 0 {
		return "", metrics, fmt.Errorf("不含可比较的评估指标或运行记录")
	}
	if report.UnknownEstimates > 0 {
		metrics[4] = nil
	}
	name := report.Model
	if report.Name != "" {
		name = report.Name
	}
	if name == "" {
		name = path
	}
	escape := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\\", "&#92;", "|", "&#124;", "\n", " ", "\r", " ", "`", "&#96;", "*", "&#42;", "_", "&#95;", "[", "&#91;", "]", "&#93;")
	return escape.Replace(name), metrics, nil
}

func (r *comparisonReport) includeRuns() {
	var duration float64
	var passed, reviews int
	var models []string
	seen := make(map[string]bool)
	for _, run := range r.Runs {
		duration += float64(run.DurationMillis)
		if run.Model != "" && !seen[run.Model] {
			models = append(models, run.Model)
			seen[run.Model] = true
		}
		if run.Input.Stage == "review" {
			reviews++
			if run.Status == "succeeded" && run.Output.Passed {
				passed++
			}
		}
	}
	if r.TotalLatency == nil {
		r.TotalLatency = &duration
	}
	if r.PassRate == nil && reviews > 0 {
		rate := float64(passed) / float64(reviews)
		r.PassRate = &rate
	}
	if r.Model == "" {
		r.Model = strings.Join(models, " / ")
	}
}

func runCompare(args []string, stdout, stderr io.Writer) int {
	table, err := CompareReports(args)
	if err == nil {
		_, err = io.WriteString(stdout, table)
	}
	if err != nil {
		fmt.Fprintln(stderr, "对比失败：", err)
		return 1
	}
	return 0
}
