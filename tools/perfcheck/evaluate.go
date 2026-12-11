package main

import (
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
)

// MetricCheck records one budgeted metric evaluation.
type MetricCheck struct {
	Name     string  `json:"name"`
	Unit     string  `json:"unit"`
	Actual   float64 `json:"actual"`
	Budget   float64 `json:"budget"`
	Delta    float64 `json:"delta"`
	DeltaPct float64 `json:"delta_pct"`
	Passed   bool    `json:"passed"`
}

// UnmeasuredMetric records a budget that could not be evaluated.
type UnmeasuredMetric struct {
	Name     string  `json:"name"`
	Unit     string  `json:"unit"`
	Budget   float64 `json:"budget"`
	Required bool    `json:"required"`
}

// EvaluationResult is the outcome of checking a Report against perf-budgets.yaml.
type EvaluationResult struct {
	Profile         string             `json:"profile"`
	Workload        string             `json:"workload"`
	RefreshHz       float64            `json:"refresh_hz"`
	BaselineStatus  string             `json:"baseline_status"`
	Passed          bool               `json:"passed"`
	CheckedCount    int                `json:"checked_count"`
	FailedCount     int                `json:"failed_count"`
	Checks          []MetricCheck      `json:"checks"`
	Unmeasured      []UnmeasuredMetric `json:"unmeasured,omitempty"`
	MissingRequired int                `json:"missing_required_count"`
}

// Evaluate checks all present metrics in rep against the matching (profile, workload)
// regression budget in manifest.
func Evaluate(manifest *BudgetManifest, rep *Report) (*EvaluationResult, error) {
	if err := validateReport(rep); err != nil {
		return nil, err
	}
	budget, ok := manifest.FindBudget(rep.Profile, rep.Workload)
	if !ok {
		return nil, fmt.Errorf("no regression budget defined for profile=%q workload=%q", rep.Profile, rep.Workload)
	}

	// Allow fractional display rates such as 119.88 Hz for a 120 Hz profile.
	const refreshTolerance = 0.002
	profile := manifest.Profiles[rep.Profile]
	if math.Abs(rep.RefreshHz-profile.RefreshHz) > profile.RefreshHz*refreshTolerance {
		return nil, fmt.Errorf("report refresh_hz %g does not match profile %q refresh_hz %g",
			rep.RefreshHz, rep.Profile, profile.RefreshHz)
	}

	res := &EvaluationResult{
		Profile:        rep.Profile,
		Workload:       rep.Workload,
		RefreshHz:      rep.RefreshHz,
		BaselineStatus: budget.BaselineStatus,
		Passed:         true,
	}

	// These formats always produce a frame summary for a successful ingest.
	// Other fields depend on the available samples or trace columns.
	frameSummaryRequired := rep.SourceFormat == "nsgo-fps" || rep.SourceFormat == "gfxinfo" ||
		rep.SourceFormat == "frametimeline"
	checkMax := func(name, unit string, actual, limit *float64) {
		if limit == nil {
			return
		}
		if actual == nil {
			var required bool
			switch name {
			case "frame_time_ms.p50", "frame_time_ms.p95", "frame_time_ms.p99", "dropped_frames_pct", "jank_pct":
				required = frameSummaryRequired
			}
			res.Unmeasured = append(res.Unmeasured, UnmeasuredMetric{Name: name, Unit: unit, Budget: round3(*limit), Required: required})
			if required {
				res.MissingRequired++
				res.Passed = false
			}
			return
		}
		delta := *actual - *limit
		var deltaPct float64
		if *limit > 0 {
			deltaPct = (delta / *limit) * 100
		}
		passed := *actual <= *limit
		res.Checks = append(res.Checks, MetricCheck{
			Name:     name,
			Unit:     unit,
			Actual:   round3(*actual),
			Budget:   round3(*limit),
			Delta:    round3(delta),
			DeltaPct: round3(deltaPct),
			Passed:   passed,
		})
		res.CheckedCount++
		if !passed {
			res.Passed = false
			res.FailedCount++
		}
	}

	m := rep.Metrics
	checkMax("frame_time_ms.p50", "ms", m.FrameTimeMs.P50, budget.FrameTimeMs.P50)
	checkMax("frame_time_ms.p95", "ms", m.FrameTimeMs.P95, budget.FrameTimeMs.P95)
	checkMax("frame_time_ms.p99", "ms", m.FrameTimeMs.P99, budget.FrameTimeMs.P99)

	checkMax("frame_interval_ms.p50", "ms", m.FrameIntervalMs.P50, budget.FrameIntervalMs.P50)
	checkMax("frame_interval_ms.p95", "ms", m.FrameIntervalMs.P95, budget.FrameIntervalMs.P95)
	checkMax("frame_interval_ms.p99", "ms", m.FrameIntervalMs.P99, budget.FrameIntervalMs.P99)
	checkMax("frame_interval_ms.jitter_p95", "ms", m.FrameIntervalMs.JitterP95, budget.FrameIntervalMs.JitterP95)

	checkMax("dropped_frames_pct", "%", m.DroppedFramesPct, budget.DroppedFramesPct)
	checkMax("jank_pct", "%", m.JankPct, budget.JankPct)

	checkMax("input_to_display_ms.p50", "ms", m.InputToDisplayMs.P50, budget.InputToDisplayMs.P50)
	checkMax("input_to_display_ms.p95", "ms", m.InputToDisplayMs.P95, budget.InputToDisplayMs.P95)
	checkMax("input_to_display_ms.p99", "ms", m.InputToDisplayMs.P99, budget.InputToDisplayMs.P99)

	checkMax("cpu_pct.total", "%", m.CPUPct.Total, budget.CPUPct.Total)
	checkMax("cpu_pct.engine", "%", m.CPUPct.Engine, budget.CPUPct.Engine)
	checkMax("cpu_pct.ipc", "%", m.CPUPct.IPC, budget.CPUPct.IPC)
	checkMax("cpu_pct.native_render", "%", m.CPUPct.NativeRender, budget.CPUPct.NativeRender)
	checkMax("cpu_pct.gpu", "%", m.CPUPct.GPU, budget.CPUPct.GPU)
	checkMax("cpu_pct.go_gc", "%", m.CPUPct.GoGC, budget.CPUPct.GoGC)

	checkMax("stage_time_ms.engine", "ms", m.StageTimeMs.Engine, budget.StageTimeMs.Engine)
	checkMax("stage_time_ms.ipc", "ms", m.StageTimeMs.IPC, budget.StageTimeMs.IPC)
	checkMax("stage_time_ms.native_render", "ms", m.StageTimeMs.NativeRender, budget.StageTimeMs.NativeRender)
	checkMax("stage_time_ms.gpu", "ms", m.StageTimeMs.GPU, budget.StageTimeMs.GPU)
	checkMax("stage_time_ms.go_gc", "ms", m.StageTimeMs.GoGC, budget.StageTimeMs.GoGC)

	checkMax("rss_mb", "MB", m.RSSMB, budget.RSSMB)

	checkMax("gc.pause_p95_ms", "ms", m.GC.PauseP95Ms, budget.GC.PauseP95Ms)
	checkMax("gc.pause_p99_ms", "ms", m.GC.PauseP99Ms, budget.GC.PauseP99Ms)
	checkMax("gc.cycles_per_sec", "/s", m.GC.CyclesPerSec, budget.GC.CyclesPerSec)

	checkMax("commit.items_mean", "items", m.Commit.ItemsMean, budget.Commit.ItemsMean)
	checkMax("commit.items_p95", "items", m.Commit.ItemsP95, budget.Commit.ItemsP95)
	checkMax("commit.bytes_mean", "B", m.Commit.BytesMean, budget.Commit.BytesMean)

	if res.CheckedCount == 0 && res.MissingRequired == 0 {
		return nil, fmt.Errorf("report for %s/%s contains no metrics matching any budgeted field", rep.Profile, rep.Workload)
	}
	return res, nil
}

func (res *EvaluationResult) budgetError() error {
	if res.MissingRequired > 0 {
		return fmt.Errorf("perf budget evaluation is missing %d required metric(s) for %s/%s",
			res.MissingRequired, res.Profile, res.Workload)
	}
	if !res.Passed {
		return fmt.Errorf("perf budget regression: %d of %d metric(s) exceeded budget for %s/%s",
			res.FailedCount, res.CheckedCount, res.Profile, res.Workload)
	}
	return nil
}

// ComparisonRow compares one metric of NSGo against one or more comparators
// (such as nsh or recyclerview).
type ComparisonRow struct {
	Metric      string             `json:"metric"`
	Unit        string             `json:"unit"`
	NSGo        float64            `json:"nsgo"`
	Budget      *float64           `json:"budget,omitempty"`
	Comparators map[string]float64 `json:"comparators,omitempty"`
	Deltas      map[string]float64 `json:"deltas,omitempty"`
}

// ComparisonReport combines an NSGo budget check with comparator deltas.
type ComparisonReport struct {
	Profile    string            `json:"profile"`
	Workload   string            `json:"workload"`
	RefreshHz  float64           `json:"refresh_hz"`
	Evaluation *EvaluationResult `json:"evaluation,omitempty"`
	Rows       []ComparisonRow   `json:"rows"`
}

// Compare produces a side-by-side comparison between nsgoRep and named
// comparator reports (e.g. "nsh", "recyclerview").
func Compare(manifest *BudgetManifest, nsgoRep *Report, comparators map[string]*Report) (*ComparisonReport, error) {
	if err := validateReport(nsgoRep); err != nil {
		return nil, err
	}
	var eval *EvaluationResult
	var budget *BudgetEntry
	if manifest != nil {
		if b, ok := manifest.FindBudget(nsgoRep.Profile, nsgoRep.Workload); ok {
			budget = b
			var err error
			eval, err = Evaluate(manifest, nsgoRep)
			if err != nil {
				return nil, err
			}
		}
	}

	out := &ComparisonReport{
		Profile:    nsgoRep.Profile,
		Workload:   nsgoRep.Workload,
		RefreshHz:  nsgoRep.RefreshHz,
		Evaluation: eval,
	}

	addRow := func(metric, unit string, extract func(ReportMetrics) *float64, limit *float64) {
		nsVal := extract(nsgoRep.Metrics)
		if nsVal == nil {
			return
		}
		row := ComparisonRow{
			Metric:      metric,
			Unit:        unit,
			NSGo:        round3(*nsVal),
			Budget:      limit,
			Comparators: map[string]float64{},
			Deltas:      map[string]float64{},
		}
		for name, crep := range comparators {
			if crep == nil {
				continue
			}
			if cv := extract(crep.Metrics); cv != nil {
				row.Comparators[name] = round3(*cv)
				row.Deltas[name] = round3(*nsVal - *cv)
			}
		}
		if len(row.Comparators) == 0 {
			row.Comparators = nil
			row.Deltas = nil
		}
		out.Rows = append(out.Rows, row)
	}

	var bFT, bIn PercentileBudget
	var bIv IntervalBudget
	var bDrop, bJank, bCPU, bRSS *float64
	if budget != nil {
		bFT = budget.FrameTimeMs
		bIv = budget.FrameIntervalMs
		bDrop = budget.DroppedFramesPct
		bJank = budget.JankPct
		bIn = budget.InputToDisplayMs
		bCPU = budget.CPUPct.Total
		bRSS = budget.RSSMB
	}

	addRow("frame_time_ms.p50", "ms", func(m ReportMetrics) *float64 { return m.FrameTimeMs.P50 }, bFT.P50)
	addRow("frame_time_ms.p95", "ms", func(m ReportMetrics) *float64 { return m.FrameTimeMs.P95 }, bFT.P95)
	addRow("frame_time_ms.p99", "ms", func(m ReportMetrics) *float64 { return m.FrameTimeMs.P99 }, bFT.P99)
	addRow("frame_interval_ms.p50", "ms", func(m ReportMetrics) *float64 { return m.FrameIntervalMs.P50 }, bIv.P50)
	addRow("frame_interval_ms.p95", "ms", func(m ReportMetrics) *float64 { return m.FrameIntervalMs.P95 }, bIv.P95)
	addRow("frame_interval_ms.p99", "ms", func(m ReportMetrics) *float64 { return m.FrameIntervalMs.P99 }, bIv.P99)
	addRow("frame_interval_ms.jitter_p95", "ms", func(m ReportMetrics) *float64 { return m.FrameIntervalMs.JitterP95 }, bIv.JitterP95)
	addRow("dropped_frames_pct", "%", func(m ReportMetrics) *float64 { return m.DroppedFramesPct }, bDrop)
	addRow("jank_pct", "%", func(m ReportMetrics) *float64 { return m.JankPct }, bJank)
	addRow("input_to_display_ms.p95", "ms", func(m ReportMetrics) *float64 { return m.InputToDisplayMs.P95 }, bIn.P95)
	addRow("cpu_pct.total", "%", func(m ReportMetrics) *float64 { return m.CPUPct.Total }, bCPU)
	addRow("stage_time_ms.engine", "ms", func(m ReportMetrics) *float64 { return m.StageTimeMs.Engine }, nil)
	addRow("stage_time_ms.ipc", "ms", func(m ReportMetrics) *float64 { return m.StageTimeMs.IPC }, nil)
	addRow("stage_time_ms.native_render", "ms", func(m ReportMetrics) *float64 { return m.StageTimeMs.NativeRender }, nil)
	addRow("stage_time_ms.gpu", "ms", func(m ReportMetrics) *float64 { return m.StageTimeMs.GPU }, nil)
	addRow("rss_mb", "MB", func(m ReportMetrics) *float64 { return m.RSSMB }, bRSS)
	return out, nil
}

func formatEvaluationText(w io.Writer, res *EvaluationResult) {
	status := "PASS"
	if !res.Passed {
		status = "FAIL"
	}
	fmt.Fprintf(w, "%s  profile=%s workload=%s refresh=%.0fHz checked=%d failed=%d unmeasured=%d\n",
		status, res.Profile, res.Workload, res.RefreshHz, res.CheckedCount, res.FailedCount, len(res.Unmeasured))
	for _, c := range res.Checks {
		mark := "PASS"
		if !c.Passed {
			mark = "FAIL"
		}
		fmt.Fprintf(w, "  [%s] %-28s actual=%8.2f %-5s budget=%8.2f %-5s delta=%+8.2f (%+.1f%%)\n",
			mark, c.Name, c.Actual, c.Unit, c.Budget, c.Unit, c.Delta, c.DeltaPct)
	}
	for _, c := range res.Unmeasured {
		fmt.Fprintf(w, "  [%s] %-28s budget=%8.2f %-5s\n", c.status(), c.Name, c.Budget, c.Unit)
	}
}

func formatEvaluationMarkdown(w io.Writer, res *EvaluationResult) {
	status := "PASS"
	if !res.Passed {
		status = "FAIL"
	}
	fmt.Fprintf(w, "### %s — `%s` / `%s` (%.0f Hz)\n\n", status, res.Profile, res.Workload, res.RefreshHz)
	fmt.Fprintln(w, "| Metric | Actual | Budget | Delta | Status |")
	fmt.Fprintln(w, "| --- | ---: | ---: | ---: | --- |")
	for _, c := range res.Checks {
		st := "PASS"
		if !c.Passed {
			st = "**FAIL**"
		}
		fmt.Fprintf(w, "| `%s` | %.2f %s | %.2f %s | %+.2f %s (%+.1f%%) | %s |\n",
			c.Name, c.Actual, c.Unit, c.Budget, c.Unit, c.Delta, c.Unit, c.DeltaPct, st)
	}
	for _, c := range res.Unmeasured {
		fmt.Fprintf(w, "| `%s` | — | %.2f %s | — | %s |\n", c.Name, c.Budget, c.Unit, c.status())
	}
}

func (m UnmeasuredMetric) status() string {
	if m.Required {
		return "MISSING REQUIRED"
	}
	return "UNMEASURED"
}

func formatComparisonMarkdown(w io.Writer, cmp *ComparisonReport) {
	names := comparatorNames(cmp)
	fmt.Fprintf(w, "### Comparison — `%s` / `%s` (%.0f Hz)\n\n", cmp.Profile, cmp.Workload, cmp.RefreshHz)
	header := "| Metric | NSGo | Budget |"
	sep := "| --- | ---: | ---: |"
	for _, n := range names {
		header += fmt.Sprintf(" %s | Δ vs %s |", n, n)
		sep += " ---: | ---: |"
	}
	fmt.Fprintln(w, header)
	fmt.Fprintln(w, sep)
	for _, row := range cmp.Rows {
		budgetStr := "—"
		if row.Budget != nil {
			budgetStr = fmt.Sprintf("%.2f %s", *row.Budget, row.Unit)
		}
		line := fmt.Sprintf("| `%s` | %.2f %s | %s |", row.Metric, row.NSGo, row.Unit, budgetStr)
		for _, n := range names {
			if cv, ok := row.Comparators[n]; ok {
				line += fmt.Sprintf(" %.2f %s | %+.2f %s |", cv, row.Unit, row.Deltas[n], row.Unit)
			} else {
				line += " — | — |"
			}
		}
		fmt.Fprintln(w, line)
	}
}

func formatComparisonText(w io.Writer, cmp *ComparisonReport) {
	names := comparatorNames(cmp)
	fmt.Fprintf(w, "Comparison profile=%s workload=%s refresh=%.0fHz\n", cmp.Profile, cmp.Workload, cmp.RefreshHz)
	for _, row := range cmp.Rows {
		var parts []string
		parts = append(parts, fmt.Sprintf("nsgo=%.2f%s", row.NSGo, row.Unit))
		if row.Budget != nil {
			parts = append(parts, fmt.Sprintf("budget=%.2f%s", *row.Budget, row.Unit))
		}
		for _, n := range names {
			if cv, ok := row.Comparators[n]; ok {
				parts = append(parts, fmt.Sprintf("%s=%.2f%s (delta=%+.2f)", n, cv, row.Unit, row.Deltas[n]))
			}
		}
		fmt.Fprintf(w, "  %-28s %s\n", row.Metric, strings.Join(parts, "  "))
	}
}

func comparatorNames(cmp *ComparisonReport) []string {
	set := map[string]bool{}
	for _, r := range cmp.Rows {
		for k := range r.Comparators {
			set[k] = true
		}
	}
	names := make([]string, 0, len(set))
	for k := range set {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}
