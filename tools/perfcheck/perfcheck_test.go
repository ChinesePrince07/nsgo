package main

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRepositoryPerfBudgets(t *testing.T) {
	root := filepath.Join("..", "..")
	m, err := readBudgets(root, defaultBudgetsPath)
	if err != nil {
		t.Fatalf("committed %s is invalid: %v", defaultBudgetsPath, err)
	}
	for _, wantProfile := range []string{
		"linux-gtk-60hz",
		"windows-dwm-60hz",
		"windows-dwm-high-hz",
		"android-emulator-60hz",
		"android-device-60hz",
		"android-device-120hz",
	} {
		if _, ok := m.Profiles[wantProfile]; !ok {
			t.Errorf("missing required profile %q in %s", wantProfile, defaultBudgetsPath)
		}
	}
	for _, wantWorkload := range []string{
		"datatable-tick",
		"datatable-scroll",
		"stack-slides",
		"list-variable-fling",
		"animations",
	} {
		if _, ok := m.Workloads[wantWorkload]; !ok {
			t.Errorf("missing required workload %q in %s", wantWorkload, defaultBudgetsPath)
		}
	}
	// Ensure Android 60 Hz and 120 Hz real-device profiles both budget variable-height list flings (#3822).
	for _, prof := range []string{"android-device-60hz", "android-device-120hz"} {
		if _, ok := m.FindBudget(prof, "list-variable-fling"); !ok {
			t.Errorf("missing list-variable-fling budget for %s", prof)
		}
	}
}

func TestValidateBudgetsRejectsInvalidManifests(t *testing.T) {
	validData, err := os.ReadFile(filepath.Join("..", "..", defaultBudgetsPath))
	if err != nil {
		t.Fatal(err)
	}
	valid := string(validData)

	cases := []struct {
		name    string
		mutate  func(string) string
		wantErr string
	}{
		{
			name:    "unsupported version",
			mutate:  func(s string) string { return strings.Replace(s, "version: 1", "version: 2", 1) },
			wantErr: "version 2",
		},
		{
			name:    "unknown field",
			mutate:  func(s string) string { return s + "\nextra_field: true\n" },
			wantErr: "extra_field",
		},
		{
			name: "non-monotonic frame time percentiles",
			mutate: func(s string) string {
				return strings.Replace(s, "frame_time_ms: { p50: 4.5, p95: 8.5, p99: 14.0 }",
					"frame_time_ms: { p50: 9.0, p95: 8.5, p99: 14.0 }", 1)
			},
			wantErr: "p50 (9.00) > p95 (8.50)",
		},
		{
			name: "frame interval below nominal refresh period",
			mutate: func(s string) string {
				return strings.Replace(s, "frame_interval_ms: { p50: 17.5, p95: 19.0, p99: 22.0, jitter_p95: 2.5 }",
					"frame_interval_ms: { p50: 10.0, p95: 19.0, p99: 22.0, jitter_p95: 2.5 }", 1)
			},
			wantErr: "below nominal refresh period",
		},
		{
			name: "dropped frames over 100%",
			mutate: func(s string) string {
				return strings.Replace(s, "dropped_frames_pct: 1.0", "dropped_frames_pct: 120.0", 1)
			},
			wantErr: "in [0, 100]",
		},
		{
			name: "invalid baseline status",
			mutate: func(s string) string {
				return strings.Replace(s, "baseline_status: pending_hardware_capture", "baseline_status: guessed", 1)
			},
			wantErr: "baseline_status",
		},
		{
			name: "missing android 120hz real device",
			mutate: func(s string) string {
				return strings.Replace(s, "refresh_hz: 120", "refresh_hz: 90", 1)
			},
			wantErr: "Android 60 Hz and 120 Hz",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mutated := tc.mutate(valid)
			if mutated == valid {
				t.Fatalf("mutation did not change manifest")
			}
			_, err := parseBudgets([]byte(mutated))
			if err == nil {
				t.Fatalf("expected validation error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestPercentilesAnd60vs120HzIntervalMath(t *testing.T) {
	samples := make([]float64, 100)
	for i := range samples {
		samples[i] = float64(i + 1)
	}
	p := computePercentiles(samples)
	if *p.P50 != 50 || *p.P95 != 95 || *p.P99 != 99 || *p.Max != 100 {
		t.Fatalf("percentiles = %+v, want 50/95/99/100", p)
	}

	// 120 Hz nominal period is 8.333 ms. 95 smooth frames + 5 double-vsync (16.667 ms) stalls.
	intervals120 := make([]float64, 100)
	for i := range 95 {
		intervals120[i] = 8.333
	}
	for i := 95; i < 100; i++ {
		intervals120[i] = 16.667
	}
	iv := computeIntervalMetrics(intervals120, 120)
	if math.Abs(*iv.P50-8.333) > 0.01 {
		t.Errorf("120Hz p50 = %.3f, want ~8.333", *iv.P50)
	}
	if math.Abs(*iv.P99-16.667) > 0.01 {
		t.Errorf("120Hz p99 = %.3f, want ~16.667", *iv.P99)
	}
	if *iv.JitterP95 > 0.02 {
		t.Errorf("120Hz jitter_p95 = %.3f, want <= 0.02", *iv.JitterP95)
	}
	if math.Abs(*iv.JitterP99-8.333) > 0.02 {
		t.Errorf("120Hz jitter_p99 = %.3f, want ~8.333", *iv.JitterP99)
	}
}

func TestIngestNSGoFPSLog(t *testing.T) {
	logData := `
    perf mark list-variable-fling:fling-down
    perf fps 118 (max 120) frame 2.40ms p50 2.20ms p95 5.10ms p99 7.20ms max 8.10ms interval p50 8.35ms p95 9.10ms p99 16.40ms dropped 1% commits 118/s app 0.40ms core 0.90ms items 54 latency 0.60ms p95 1.10ms engine 22% passes 118/s gc 1.00/s pause p95 0.60ms p99 1.10ms text round trip 0.30ms p95 0.80ms cpu 88% memory 142.5MB
    perf mark list-variable-fling:reversal
    perf fps 115 (max 120) frame 3.10ms p50 2.80ms p95 6.20ms p99 8.40ms max 9.20ms interval p50 8.40ms p95 9.40ms p99 16.60ms dropped 2% commits 115/s app 0.50ms core 1.10ms items 72 latency 0.70ms p95 1.30ms engine 28% passes 115/s gc 1.50/s pause p95 0.80ms p99 1.50ms text round trip 0.40ms p95 0.90ms cpu 96% memory 148.0MB
    perf mark list-variable-fling:fling-up
    perf fps 119 (max 120) frame 2.30ms p50 2.10ms p95 4.80ms p99 6.80ms max 7.50ms interval p50 8.34ms p95 8.90ms p99 12.10ms dropped 0% commits 119/s app 0.35ms core 0.85ms items 48 latency 0.55ms p95 1.00ms engine 20% passes 119/s gc 0.50/s pause p95 0.50ms p99 0.90ms text round trip 0.25ms p95 0.70ms cpu 84% memory 146.0MB
    perf mark -
    perf fps 10 (max 120) frame 50.00ms p50 50.00ms p95 50.00ms p99 50.00ms max 50.00ms dropped 90% commits 1/s app 1.00ms core 1.00ms items 1 latency 1.00ms engine 1% passes 1/s cpu 200% memory 999.0MB
`
	rep, err := ingestNSGoFPSLog([]byte(logData), "android-device-120hz", "list-variable-fling", "list-variable-fling", 120)
	if err != nil {
		t.Fatalf("ingestNSGoFPSLog: %v", err)
	}
	if rep.SampleCount != 3 {
		t.Fatalf("sample_count = %d, want 3 (unmarked tail must be ignored)", rep.SampleCount)
	}
	if len(rep.Phases) != 3 {
		t.Fatalf("phases = %d, want 3 (fling-down, reversal, fling-up)", len(rep.Phases))
	}
	if *rep.Metrics.FrameTimeMs.P50 != 2.2 || *rep.Metrics.FrameTimeMs.P95 != 5.1 || *rep.Metrics.FrameTimeMs.P99 != 7.2 {
		t.Errorf("frame time percentiles = %+v", rep.Metrics.FrameTimeMs)
	}
	if *rep.Metrics.FrameIntervalMs.P95 != 9.1 || *rep.Metrics.FrameIntervalMs.JitterP95 <= 0 {
		t.Errorf("interval metrics = %+v", rep.Metrics.FrameIntervalMs)
	}
	if *rep.Metrics.RSSMB != 148.0 {
		t.Errorf("rss_mb = %.1f, want peak 148.0", *rep.Metrics.RSSMB)
	}
	if *rep.Metrics.GC.PauseP95Ms != 0.6 || *rep.Metrics.GC.CyclesPerSec != 1.0 {
		t.Errorf("gc metrics = %+v", rep.Metrics.GC)
	}
	if *rep.Metrics.StageTimeMs.IPC < 0.8 {
		t.Errorf("ipc stage should include batch latency + text round trip, got %v", *rep.Metrics.StageTimeMs.IPC)
	}
	if rev := rep.Phases["reversal"]; *rev.FrameTimeMs.P95 != 6.2 {
		t.Errorf("reversal phase p95 = %v, want 6.2", rev.FrameTimeMs.P95)
	}
}

func TestIngestAndroidGfxInfo60And120Hz(t *testing.T) {
	// Build a realistic Android API 33+ dumpsys gfxinfo framestats block with:
	// - 1 outlier row (Flags=1) that must be ignored
	// - 9 smooth frames (duration 5.0 ms, interval 8.333 ms at 120 Hz)
	// - 1 slow frame (duration 11.0 ms -> dropped at 120 Hz, NOT dropped at 60 Hz!)
	var b strings.Builder
	b.WriteString("Applications Graphics Acceleration Info:\n---PROFILEDATA---\n")
	b.WriteString("Flags,IntendedVsync,Vsync,OldestInputEvent,NewestInputEvent,HandleInputStart,AnimationStart,PerformTraversalsStart,DrawStart,SyncQueued,SyncStart,IssueDrawCommandsStart,SwapBuffers,FrameCompleted,DequeueBufferDuration,QueueBufferDuration,GpuCompleted,SwapBuffersCompleted,DisplayPresentTime,\n")
	// Outlier row (Flags=1)
	b.WriteString("1,1000000000,1000000000,999000000,999000000,1000100000,1000200000,1000300000,1000400000,1040000000,1040100000,1040200000,1045000000,1050000000,0,0,1055000000,1050000000,1060000000,\n")

	base := int64(2_000_000_000)
	step := int64(8_333_333) // 120 Hz
	for i := range 10 {
		intended := base + int64(i)*step
		oldestIn := intended - 2_000_000 // 2 ms before vsync
		handleIn := intended + 200_000
		syncQueued := intended + 3_000_000
		issueStart := intended + 3_200_000
		completed := intended + 4_500_000
		gpuDone := intended + 5_000_000
		present := intended + 8_333_333
		if i == 9 {
			// Slow frame: 11 ms total (exceeds 8.333 ms 120 Hz budget, within 16.667 ms 60 Hz budget)
			syncQueued = intended + 7_000_000
			completed = intended + 10_000_000
			gpuDone = intended + 11_000_000
			present = intended + 16_666_666
		}
		b.WriteString(strings.Join([]string{
			"0",
			i64(intended), i64(intended), i64(oldestIn), i64(oldestIn),
			i64(handleIn), i64(handleIn + 100_000), i64(handleIn + 200_000), i64(handleIn + 1_000_000),
			i64(syncQueued), i64(syncQueued + 100_000), i64(issueStart), i64(completed - 100_000),
			i64(completed), "0", "0", i64(gpuDone), i64(completed), i64(present),
		}, ",") + ",\n")
	}
	b.WriteString("---PROFILEDATA---\n")

	rep120, err := ingestAndroidGfxInfo([]byte(b.String()), "android-device-120hz", "list-variable-fling", 120)
	if err != nil {
		t.Fatalf("ingestAndroidGfxInfo 120Hz: %v", err)
	}
	if rep120.Metrics.FrameCount != 10 {
		t.Fatalf("frame_count = %d, want 10 (outlier ignored)", rep120.Metrics.FrameCount)
	}
	if *rep120.Metrics.FrameTimeMs.P50 != 5.0 || *rep120.Metrics.FrameTimeMs.P99 != 11.0 {
		t.Errorf("120Hz frame time = %+v, want p50=5.0 p99=11.0", rep120.Metrics.FrameTimeMs)
	}
	if *rep120.Metrics.DroppedFramesPct != 10.0 || rep120.Metrics.JankFrames != 1 {
		t.Errorf("120Hz dropped=%.1f%% jank=%d, want 10%% / 1", *rep120.Metrics.DroppedFramesPct, rep120.Metrics.JankFrames)
	}
	if *rep120.Metrics.InputToDisplayMs.P50 < 10.0 {
		t.Errorf("input_to_display p50 = %v, want ~10.333 ms", *rep120.Metrics.InputToDisplayMs.P50)
	}
	if *rep120.Metrics.StageTimeMs.NativeRender <= 0 || *rep120.Metrics.StageTimeMs.GPU <= 0 {
		t.Errorf("expected positive native_render and gpu stages: %+v", rep120.Metrics.StageTimeMs)
	}

	// Same trace evaluated at 60 Hz (16.667 ms budget): 11 ms frame is NOT dropped.
	rep60, err := ingestAndroidGfxInfo([]byte(b.String()), "android-device-60hz", "list-variable-fling", 60)
	if err != nil {
		t.Fatalf("ingestAndroidGfxInfo 60Hz: %v", err)
	}
	if *rep60.Metrics.DroppedFramesPct != 0 {
		t.Errorf("60Hz dropped = %.1f%%, want 0%%", *rep60.Metrics.DroppedFramesPct)
	}
}

func TestIngestAndroidFrameTimelineAndFlingPhases(t *testing.T) {
	csvData := `vsync_id,intended_vsync_ns,actual_start_ns,actual_end_ns,present_time_ns,deadline_ns,jank_type,phase,input_to_display_ms,go_engine_ms,ipc_ms,java_ui_ms,gpu_ms,go_gc_ms,cpu_total_pct,cpu_engine_pct,cpu_ipc_pct,cpu_native_pct,cpu_gpu_pct,cpu_gc_pct,rss_mb,gc_pause_ms,gc_cycles_per_sec,commit_items,commit_bytes
100,1000000000,1000100000,1003000000,1008333333,1008333333,None,fling-down,11.0,1.2,0.5,2.0,1.4,0.2,85,28,10,40,14,3,165,0.4,1.2,48,24000
101,1008333333,1008433333,1011433333,1016666666,1016666666,None,fling-down,11.5,1.3,0.6,2.1,1.5,0.2,88,30,11,42,15,3,168,0.5,1.2,52,26000
102,1016666666,1016766666,1026166666,1033333333,1025000000,App Deadline Missed,reversal,19.0,1.9,0.9,4.2,2.4,0.6,105,36,13,50,18,4,174,1.1,2.0,96,42000
103,1033333333,1033433333,1036433333,1041666666,1041666666,None,fling-up,11.2,1.1,0.5,1.9,1.3,0.2,82,26,9,39,14,2,172,0.4,1.0,44,22000
`
	rep, err := ingestFrameTimeline([]byte(csvData), "android-device-120hz", "list-variable-fling", 120)
	if err != nil {
		t.Fatalf("ingestFrameTimeline csv: %v", err)
	}
	if rep.Metrics.FrameCount != 4 || rep.Metrics.JankFrames != 1 || *rep.Metrics.JankPct != 25.0 {
		t.Fatalf("unexpected frame/jank counts: count=%d jank=%d pct=%v",
			rep.Metrics.FrameCount, rep.Metrics.JankFrames, rep.Metrics.JankPct)
	}
	if len(rep.Phases) != 3 {
		t.Fatalf("expected 3 phases (fling-down, reversal, fling-up), got %d", len(rep.Phases))
	}
	if rev := rep.Phases["reversal"]; rev.JankFrames != 1 || *rev.JankPct != 100.0 {
		t.Errorf("reversal phase should capture the jank frame: %+v", rev)
	}
	if *rep.Metrics.StageTimeMs.Engine <= 0 || *rep.Metrics.StageTimeMs.IPC <= 0 ||
		*rep.Metrics.StageTimeMs.NativeRender <= 0 || *rep.Metrics.StageTimeMs.GPU <= 0 ||
		*rep.Metrics.StageTimeMs.GoGC <= 0 {
		t.Errorf("expected all 5 subsystem stages populated: %+v", rep.Metrics.StageTimeMs)
	}
	if *rep.Metrics.FrameIntervalMs.P99 < 16.5 {
		t.Errorf("expected 16.67ms double-vsync interval stall at p99, got %v", *rep.Metrics.FrameIntervalMs.P99)
	}

	// Verify JSON array format produces equivalent parsing.
	jsonData := `[{"vsync_id":1,"intended_vsync_ns":1000000000,"actual_end_ns":1003000000,"present_time_ns":1008333333,"deadline_ns":1008333333,"jank_type":"None","phase":"fling-down","go_engine_ms":1.1}]`
	jrep, err := ingestFrameTimeline([]byte(jsonData), "android-device-120hz", "list-variable-fling", 120)
	if err != nil {
		t.Fatalf("ingestFrameTimeline json: %v", err)
	}
	if jrep.Metrics.FrameCount != 1 || *jrep.Metrics.JankPct != 0 {
		t.Errorf("json frametimeline metrics = %+v", jrep.Metrics)
	}
}

func TestEvaluateBudgetsPassAndFail(t *testing.T) {
	root := filepath.Join("..", "..")
	m, err := readBudgets(root, defaultBudgetsPath)
	if err != nil {
		t.Fatal(err)
	}

	passing := &Report{
		Schema:    1,
		Profile:   "android-device-120hz",
		Workload:  "list-variable-fling",
		RefreshHz: 120,
		Metrics: ReportMetrics{
			FrameTimeMs:      PercentileMetrics{P50: ptr(2.8), P95: ptr(6.1), P99: ptr(8.9)},
			FrameIntervalMs:  IntervalMetrics{P50: ptr(8.35), P95: ptr(9.1), P99: ptr(16.6), JitterP95: ptr(0.8)},
			DroppedFramesPct: ptr(0.8),
			JankPct:          ptr(1.0),
			InputToDisplayMs: PercentileMetrics{P50: ptr(12.0), P95: ptr(17.0), P99: ptr(22.0)},
			CPUPct:           SubsystemCPUMetrics{Total: ptr(95.0), Engine: ptr(30.0), IPC: ptr(11.0), NativeRender: ptr(45.0), GPU: ptr(16.0), GoGC: ptr(3.5)},
			StageTimeMs:      SubsystemStageMs{Engine: ptr(1.4), IPC: ptr(0.7), NativeRender: ptr(2.8), GPU: ptr(1.9), GoGC: ptr(0.5)},
			RSSMB:            ptr(175.0),
			GC:               GCMetrics{PauseP95Ms: ptr(0.9), PauseP99Ms: ptr(2.1), CyclesPerSec: ptr(1.8)},
			Commit:           CommitMetrics{ItemsMean: ptr(60.0), ItemsP95: ptr(180.0), BytesMean: ptr(32000)},
		},
	}

	res, err := Evaluate(m, passing)
	if err != nil {
		t.Fatalf("Evaluate passing: %v", err)
	}
	if !res.Passed || res.FailedCount != 0 || res.CheckedCount < 20 {
		t.Fatalf("expected all checks to pass, got passed=%v checked=%d failed=%d", res.Passed, res.CheckedCount, res.FailedCount)
	}

	// Introduce regressions in frame_time_ms.p95, jank_pct, and cpu_pct.native_render.
	regressing := *passing
	regressing.Metrics.FrameTimeMs.P95 = ptr(9.4)
	regressing.Metrics.JankPct = ptr(4.2)
	regressing.Metrics.CPUPct.NativeRender = ptr(68.0)

	failRes, err := Evaluate(m, &regressing)
	if err != nil {
		t.Fatalf("Evaluate regressing: %v", err)
	}
	if failRes.Passed || failRes.FailedCount != 3 {
		t.Fatalf("expected 3 failures, got passed=%v failed=%d", failRes.Passed, failRes.FailedCount)
	}

	var md bytes.Buffer
	formatEvaluationMarkdown(&md, failRes)
	for _, want := range []string{"### FAIL", "`frame_time_ms.p95`", "`jank_pct`", "`cpu_pct.native_render`", "**FAIL**"} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("markdown output missing %q:\n%s", want, md.String())
		}
	}
}

func TestCompareNSGoVsNSHAndRecyclerViewAndCLI(t *testing.T) {
	root := filepath.Join("..", "..")
	tmp := t.TempDir()

	// 1. validate CLI
	var out bytes.Buffer
	if err := run(root, []string{"validate"}, &out); err != nil {
		t.Fatalf("CLI validate failed: %v", err)
	}
	if !strings.Contains(out.String(), "valid perf-budgets.yaml") {
		t.Errorf("validate output = %q", out.String())
	}

	// 2. ingest FrameTimeline CSV -> JSON report
	tracePath := filepath.Join(tmp, "trace.csv")
	traceCSV := `vsync_id,intended_vsync_ns,actual_start_ns,actual_end_ns,present_time_ns,deadline_ns,jank_type,phase,input_to_display_ms,go_engine_ms,ipc_ms,java_ui_ms,gpu_ms,go_gc_ms,cpu_total_pct,rss_mb
1,1000000000,1000050000,1002900000,1008333333,1008333333,None,fling-down,11.0,1.2,0.5,2.2,1.5,0.3,92,170
2,1008333333,1008383333,1011333333,1016666666,1016666666,None,reversal,12.0,1.4,0.6,2.5,1.6,0.3,96,172
`
	if err := os.WriteFile(tracePath, []byte(traceCSV), 0o644); err != nil {
		t.Fatal(err)
	}
	nsgoReportPath := filepath.Join(tmp, "nsgo.json")
	out.Reset()
	if err := run(root, []string{
		"ingest", "-profile", "android-device-120hz", "-workload", "list-variable-fling",
		"-input", tracePath, "-out", nsgoReportPath,
	}, &out); err != nil {
		t.Fatalf("CLI ingest failed: %v", err)
	}

	// 3. check CLI (passes)
	out.Reset()
	if err := run(root, []string{"check", "-report", nsgoReportPath, "-format", "json"}, &out); err != nil {
		t.Fatalf("CLI check failed on within-budget report: %v", err)
	}
	var evalOut EvaluationResult
	if err := json.Unmarshal(out.Bytes(), &evalOut); err != nil {
		t.Fatalf("parse check JSON output: %v", err)
	}
	if !evalOut.Passed {
		t.Fatalf("expected check pass, got %+v", evalOut)
	}

	// 4. check CLI fails non-zero when regressing
	badReportPath := filepath.Join(tmp, "bad.json")
	bad := &Report{
		Schema:    1,
		Profile:   "linux-gtk-60hz",
		Workload:  "datatable-scroll",
		RefreshHz: 60,
		Metrics: ReportMetrics{
			FrameTimeMs: PercentileMetrics{P50: ptr(6.5), P95: ptr(12.0), P99: ptr(19.0)},
			CPUPct:      SubsystemCPUMetrics{Total: ptr(75.0)},
		},
	}
	if err := writeReportJSON(badReportPath, bad); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run(root, []string{"check", "-report", badReportPath}, &out); err == nil {
		t.Fatalf("expected non-zero error for regressing report, output:\n%s", out.String())
	} else if !strings.Contains(err.Error(), "perf budget regression") {
		t.Errorf("unexpected error: %v", err)
	}

	// 5. compare CLI against NSH & native RecyclerView
	nshPath := filepath.Join(tmp, "nsh.json")
	rvPath := filepath.Join(tmp, "recyclerview.json")
	nshRep := &Report{
		Schema: 1, Profile: "android-device-120hz", Workload: "list-variable-fling", RefreshHz: 120, Comparator: "nsh",
		Metrics: ReportMetrics{
			FrameTimeMs:     PercentileMetrics{P50: ptr(2.4), P95: ptr(4.8), P99: ptr(7.2)},
			FrameIntervalMs: IntervalMetrics{P50: ptr(8.33), P95: ptr(8.6), P99: ptr(9.5), JitterP95: ptr(0.3)},
			JankPct:         ptr(0.5),
			CPUPct:          SubsystemCPUMetrics{Total: ptr(78.0)},
		},
	}
	rvRep := &Report{
		Schema: 1, Profile: "android-device-120hz", Workload: "list-variable-fling", RefreshHz: 120, Comparator: "recyclerview",
		Metrics: ReportMetrics{
			FrameTimeMs:     PercentileMetrics{P50: ptr(2.1), P95: ptr(4.2), P99: ptr(6.5)},
			FrameIntervalMs: IntervalMetrics{P50: ptr(8.33), P95: ptr(8.5), P99: ptr(9.0), JitterP95: ptr(0.2)},
			JankPct:         ptr(0.2),
			CPUPct:          SubsystemCPUMetrics{Total: ptr(64.0)},
		},
	}
	if err := writeReportJSON(nshPath, nshRep); err != nil {
		t.Fatal(err)
	}
	if err := writeReportJSON(rvPath, rvRep); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := run(root, []string{
		"compare", "-nsgo", nsgoReportPath, "-nsh", nshPath, "-recyclerview", rvPath, "-format", "markdown", "-fail-on-budget",
	}, &out); err != nil {
		t.Fatalf("CLI compare failed: %v", err)
	}
	for _, want := range []string{"### Comparison", "| `frame_time_ms.p95` |", "nsh", "recyclerview", "Δ vs recyclerview"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("compare markdown missing %q:\n%s", want, out.String())
		}
	}
}

func i64(v int64) string { return strconv.FormatInt(v, 10) }

func TestCheckReportsUnmeasuredMetrics(t *testing.T) {
	root := filepath.Join("..", "..")
	path := filepath.Join(t.TempDir(), "report.json")
	report := &Report{
		Schema: 1, Profile: "android-device-120hz", Workload: "list-variable-fling", RefreshHz: 120,
		Metrics: ReportMetrics{FrameTimeMs: PercentileMetrics{P50: ptr(1.0)}},
	}
	if err := writeReportJSON(path, report); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"text", "markdown", "json"} {
		t.Run(format, func(t *testing.T) {
			var out bytes.Buffer
			if err := run(root, []string{"check", "-report", path, "-format", format}, &out); err != nil {
				t.Fatal(err)
			}
			for _, metric := range []string{"frame_time_ms.p95", "frame_time_ms.p99", "rss_mb"} {
				if !strings.Contains(out.String(), metric) {
					t.Errorf("%s output omits unmeasured metric %s:\n%s", format, metric, &out)
				}
			}
		})
	}

	for _, source := range []string{"gfxinfo", "nsgo-fps"} {
		t.Run(source, func(t *testing.T) {
			report.SourceFormat = source
			if err := writeReportJSON(path, report); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err := run(root, []string{"check", "-report", path}, &out)
			if err == nil || !strings.Contains(err.Error(), "required") {
				t.Fatalf("check error = %v, want missing required metrics\n%s", err, &out)
			}
			if !strings.Contains(out.String(), "frame_time_ms.p95") {
				t.Errorf("check output omits missing frame percentile:\n%s", &out)
			}
		})
	}
}

func TestEvaluateRejectsWrongRefreshRate(t *testing.T) {
	m, err := readBudgets(filepath.Join("..", ".."), defaultBudgetsPath)
	if err != nil {
		t.Fatal(err)
	}
	report := &Report{
		Schema: 1, Profile: "android-device-120hz", Workload: "list-variable-fling", RefreshHz: 60,
		Metrics: ReportMetrics{FrameTimeMs: PercentileMetrics{P50: ptr(1.0)}},
	}
	if _, err := Evaluate(m, report); err == nil || !strings.Contains(err.Error(), "refresh_hz") {
		t.Fatalf("Evaluate error = %v, want a refresh_hz mismatch", err)
	}

	report.RefreshHz = 119.88
	if _, err := Evaluate(m, report); err != nil {
		t.Fatalf("Evaluate fractional refresh rate: %v", err)
	}
}

func TestIngestWithoutBudgetManifestRequiresExplicitDefaults(t *testing.T) {
	tmp := t.TempDir()
	manifest := filepath.Join(tmp, "missing.yaml")
	trace := filepath.Join(tmp, "trace.csv")
	if err := os.WriteFile(trace, []byte("intended_vsync_ns,actual_start_ns,actual_end_ns\n1000000000,1000050000,1002900000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"ingest", "-budgets", manifest, "-profile", "android-device-120hz",
		"-workload", "list-variable-fling", "-format", "frametimeline", "-input", trace}
	var out bytes.Buffer
	for _, flags := range [][]string{nil, {"-refresh-hz", "120"}, {"-mark", ""}} {
		err := run(tmp, append(args, flags...), &out)
		if !os.IsNotExist(err) {
			t.Errorf("ingest %v error = %v, want a missing manifest error", flags, err)
		}
	}

	out.Reset()
	if err := run(tmp, append(args, "-refresh-hz", "120", "-mark", ""), &out); err != nil {
		t.Fatalf("ingest with explicit defaults: %v", err)
	}
	var report Report
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.RefreshHz != 120 {
		t.Errorf("report refresh rate is %v, want 120", report.RefreshHz)
	}
}
