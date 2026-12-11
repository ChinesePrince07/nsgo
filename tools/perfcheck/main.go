// Command perfcheck validates NSGo's performance regression budgets manifest
// (perf-budgets.yaml), ingests reproducible performance traces (nsgo test -fps
// logs, Android dumpsys gfxinfo framestats, and Android FrameTimeline CSV/JSON),
// evaluates reports against per-profile/workload budgets, and compares NSGo
// against comparators such as NSH and native RecyclerView.
//
//	go run ./tools/perfcheck validate [-budgets perf-budgets.yaml]
//	go run ./tools/perfcheck ingest [-budgets perf-budgets.yaml] [-format auto|nsgo-fps|gfxinfo|frametimeline|json] -profile P -workload W [-mark M] [-refresh-hz N] -input FILE [-out REPORT.json]
//	go run ./tools/perfcheck check [-budgets perf-budgets.yaml] -report REPORT.json [-format text|markdown|json]
//	go run ./tools/perfcheck compare [-budgets perf-budgets.yaml] -nsgo REPORT.json [-nsh REPORT.json] [-recyclerview REPORT.json] [-format text|markdown|json]
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

func main() {
	if err := run(".", os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func usage() error {
	return errors.New("usage: perfcheck validate [-budgets PATH] | ingest -profile P -workload W -input FILE [-format auto|nsgo-fps|gfxinfo|frametimeline|json] [-mark M] [-refresh-hz N] [-comparator NAME] [-out FILE] | check [-budgets PATH] -report FILE [-format text|markdown|json] | compare [-budgets PATH] -nsgo FILE [-nsh FILE] [-recyclerview FILE] [-format text|markdown|json]")
}

func run(root string, args []string, out io.Writer) error {
	if len(args) == 0 {
		return usage()
	}
	switch cmd, rest := args[0], args[1:]; cmd {
	case "validate":
		fs := flag.NewFlagSet("validate", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		budgetsPath := fs.String("budgets", defaultBudgetsPath, "path to perf-budgets.yaml")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return usage()
		}
		m, err := readBudgets(root, *budgetsPath)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "valid %s: %d profiles, %d workloads, %d budgets\n",
			*budgetsPath, len(m.Profiles), len(m.Workloads), len(m.Budgets))
		return nil

	case "ingest":
		fs := flag.NewFlagSet("ingest", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		budgetsPath := fs.String("budgets", defaultBudgetsPath, "path to perf-budgets.yaml")
		format := fs.String("format", "auto", "input format: auto, nsgo-fps, gfxinfo, frametimeline, json")
		profile := fs.String("profile", "", "profile ID from perf-budgets.yaml")
		workload := fs.String("workload", "", "workload ID from perf-budgets.yaml")
		mark := fs.String("mark", "", "optional perf mark filter for nsgo-fps logs (defaults to workload mark)")
		refreshHz := fs.Float64("refresh-hz", 0, "display refresh rate in Hz (defaults to profile refresh_hz)")
		comparator := fs.String("comparator", "", "optional comparator name (e.g. nsh, recyclerview)")
		hardware := fs.String("hardware", "", "optional hardware description")
		inputPath := fs.String("input", "", "path to raw trace/log file")
		outPath := fs.String("out", "", "optional output path for JSON report (writes to stdout if omitted)")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() != 0 || *inputPath == "" || *profile == "" || *workload == "" {
			return usage()
		}

		raw, err := os.ReadFile(*inputPath)
		if err != nil {
			return err
		}
		detected := *format
		if detected == "auto" {
			detected = detectInputFormat(raw)
		}

		hz := *refreshHz
		markFilter := *mark
		switch detected {
		case "nsgo-fps", "gfxinfo", "frametimeline":
			markSet := false
			fs.Visit(func(f *flag.Flag) {
				if f.Name == "mark" {
					markSet = true
				}
			})
			m, manifestErr := readBudgets(root, *budgetsPath)
			if manifestErr != nil {
				if !validPositive(hz) || !markSet {
					return manifestErr
				}
			} else {
				if hz == 0 {
					p, ok := m.Profiles[*profile]
					if !ok {
						return fmt.Errorf("unknown budget profile %q", *profile)
					}
					hz = p.RefreshHz
				}
				if !markSet {
					w, ok := m.Workloads[*workload]
					if !ok {
						return fmt.Errorf("unknown budget workload %q", *workload)
					}
					markFilter = w.Mark
				}
			}
			if !validPositive(hz) {
				return fmt.Errorf("refresh-hz must be finite and positive, got %g", hz)
			}
		}

		var rep *Report
		switch detected {
		case "nsgo-fps":
			rep, err = ingestNSGoFPSLog(raw, *profile, *workload, markFilter, hz)
		case "gfxinfo":
			rep, err = ingestAndroidGfxInfo(raw, *profile, *workload, hz)
		case "frametimeline":
			rep, err = ingestFrameTimeline(raw, *profile, *workload, hz)
		case "json":
			rep, err = parseReportJSON(raw)
		default:
			return fmt.Errorf("unknown input format %q", detected)
		}
		if err != nil {
			return err
		}
		if rep.GeneratedAt == "" {
			rep.GeneratedAt = time.Now().UTC().Format(time.RFC3339)
		}
		if *comparator != "" {
			rep.Comparator = *comparator
		}
		if *hardware != "" {
			rep.Hardware = *hardware
		}

		if *outPath != "" {
			if err := writeReportJSON(*outPath, rep); err != nil {
				return err
			}
			fmt.Fprintf(out, "wrote %s (%s, %d samples)\n", *outPath, rep.SourceFormat, rep.SampleCount)
			return nil
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)

	case "check":
		fs := flag.NewFlagSet("check", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		budgetsPath := fs.String("budgets", defaultBudgetsPath, "path to perf-budgets.yaml")
		reportPath := fs.String("report", "", "path to normalized JSON perf report")
		format := fs.String("format", "text", "output format: text, markdown, json")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() != 0 || *reportPath == "" {
			return usage()
		}
		m, err := readBudgets(root, *budgetsPath)
		if err != nil {
			return err
		}
		rep, err := readReportJSON(*reportPath)
		if err != nil {
			return err
		}
		res, err := Evaluate(m, rep)
		if err != nil {
			return err
		}
		switch *format {
		case "text":
			formatEvaluationText(out, res)
		case "markdown":
			formatEvaluationMarkdown(out, res)
		case "json":
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			if err := enc.Encode(res); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown output format %q", *format)
		}
		return res.budgetError()

	case "compare":
		fs := flag.NewFlagSet("compare", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		budgetsPath := fs.String("budgets", defaultBudgetsPath, "path to perf-budgets.yaml")
		nsgoPath := fs.String("nsgo", "", "path to NSGo JSON perf report")
		nshPath := fs.String("nsh", "", "optional path to NSH JSON perf report")
		rvPath := fs.String("recyclerview", "", "optional path to native RecyclerView JSON perf report")
		format := fs.String("format", "markdown", "output format: text, markdown, json")
		failOnBudget := fs.Bool("fail-on-budget", false, "exit non-zero if NSGo exceeds its budget")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() != 0 || *nsgoPath == "" {
			return usage()
		}
		m, err := readBudgets(root, *budgetsPath)
		if err != nil {
			return err
		}
		nsgoRep, err := readReportJSON(*nsgoPath)
		if err != nil {
			return err
		}
		comps := map[string]*Report{}
		if *nshPath != "" {
			r, err := readReportJSON(*nshPath)
			if err != nil {
				return err
			}
			comps["nsh"] = r
		}
		if *rvPath != "" {
			r, err := readReportJSON(*rvPath)
			if err != nil {
				return err
			}
			comps["recyclerview"] = r
		}
		cmp, err := Compare(m, nsgoRep, comps)
		if err != nil {
			return err
		}
		switch *format {
		case "text":
			formatComparisonText(out, cmp)
		case "markdown":
			formatComparisonMarkdown(out, cmp)
		case "json":
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			if err := enc.Encode(cmp); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown output format %q", *format)
		}
		if *failOnBudget && cmp.Evaluation != nil {
			return cmp.Evaluation.budgetError()
		}
		return nil

	default:
		return usage()
	}
}

func detectInputFormat(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "nsgo-fps"
	}
	if bytes.Contains(trimmed, []byte("---PROFILEDATA---")) {
		return "gfxinfo"
	}
	if trimmed[0] == '[' {
		return "frametimeline"
	}
	if trimmed[0] == '{' {
		if bytes.Contains(trimmed, []byte(`"frames"`)) && !bytes.Contains(trimmed, []byte(`"schema"`)) {
			return "frametimeline"
		}
		return "json"
	}
	firstLine, _, _ := strings.Cut(string(trimmed), "\n")
	lower := strings.ToLower(firstLine)
	if strings.Contains(lower, "actual_end_ns") || strings.Contains(lower, "intended_vsync_ns") {
		return "frametimeline"
	}
	return "nsgo-fps"
}
