package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
)

const usage = `Usage: runfit analyze [options] <activity.fit>

Analyze one original FIT containing exactly one running session.

Options:
  --format text|json        Compact text (default) or versioned JSON
  --segments <file.json>     Explicit segments with elapsed seconds from FIT start
  --steady <start:end>      Calculate drift for an explicitly selected steady block
  --drift-metric speed|power  Output used for drift (default speed)
`

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr))
}

func runCLI(args []string, out, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(out, usage)
		return 0
	}
	if len(args) == 0 || args[0] != "analyze" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if err := analyzeCLI(args[1:], out); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(out, usage)
			return 0
		}
		fmt.Fprintf(stderr, "runfit: %v\n", err)
		return 1
	}
	return 0
}

func analyzeCLI(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("analyze", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	format := flags.String("format", "text", "")
	segmentsPath := flags.String("segments", "", "")
	steadyArg := flags.String("steady", "", "")
	metric := flags.String("drift-metric", "speed", "")
	var path string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		path, args = args[0], args[1:]
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if path == "" && flags.NArg() == 1 {
		path = flags.Arg(0)
	} else if path == "" || flags.NArg() != 0 {
		return fmt.Errorf("provide exactly one FIT path")
	}
	if *format != "text" && *format != "json" {
		return fmt.Errorf("format must be text or json")
	}
	if *metric != "speed" && *metric != "power" {
		return fmt.Errorf("drift metric must be speed or power")
	}
	var steady *window
	if *steadyArg != "" {
		parsed, err := parseWindow(*steadyArg)
		if err != nil {
			return err
		}
		steady = &parsed
	} else if *metric != "speed" {
		return fmt.Errorf("--drift-metric power requires --steady")
	}
	var segments []segmentRequest
	if *segmentsPath != "" {
		var err error
		segments, err = loadSegments(*segmentsPath)
		if err != nil {
			return err
		}
	}
	file, err := openInput(path, 64<<20)
	if err != nil {
		return err
	}
	defer file.Close()
	r, err := readFIT(file)
	if err != nil {
		return err
	}
	result, err := analyze(r, segments, steady, *metric)
	if err != nil {
		return err
	}
	if *format == "json" {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(result)
	}
	return writeText(out, result)
}

func openInput(path string, limit int64) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("input must be a regular file no larger than %d bytes: %s", limit, path)
	}
	return os.Open(path)
}

func parseWindow(text string) (window, error) {
	left, right, ok := strings.Cut(text, ":")
	a, errA := strconv.ParseFloat(left, 64)
	b, errB := strconv.ParseFloat(right, 64)
	w := window{a, b}
	if !ok || errA != nil || errB != nil || !validWindow(w, math.MaxFloat64) {
		return window{}, fmt.Errorf("steady block must be start:end in elapsed seconds, with 0 <= start < end")
	}
	return w, nil
}

func loadSegments(path string) ([]segmentRequest, error) {
	file, err := openInput(path, 64<<10)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	d := json.NewDecoder(file)
	d.DisallowUnknownFields()
	var entries []struct {
		Label string   `json:"label"`
		Kind  string   `json:"kind"`
		Start *float64 `json:"start_s"`
		End   *float64 `json:"end_s"`
	}
	if err := d.Decode(&entries); err != nil {
		return nil, fmt.Errorf("decode segments: %w", err)
	}
	if d.Decode(new(json.RawMessage)) != io.EOF {
		return nil, fmt.Errorf("segments file must contain one JSON array")
	}
	if len(entries) == 0 || len(entries) > 100 {
		return nil, fmt.Errorf("segments file must contain 1 to 100 segments")
	}
	requests := make([]segmentRequest, 0, len(entries))
	for i, req := range entries {
		if len(req.Label) > 80 {
			return nil, fmt.Errorf("segment %d label must be at most 80 bytes", i+1)
		}
		switch req.Kind {
		case "warmup", "work", "recovery", "cooldown", "split":
		default:
			return nil, fmt.Errorf("segment %d kind must be warmup, work, recovery, cooldown, or split", i+1)
		}
		if req.Start == nil || req.End == nil || !validWindow(window{*req.Start, *req.End}, math.MaxFloat64) {
			return nil, fmt.Errorf("segment %d needs valid start_s and end_s", i+1)
		}
		requests = append(requests, segmentRequest{Label: asciiLabel(req.Label), Kind: req.Kind, window: window{*req.Start, *req.End}})
	}
	return requests, nil
}

func writeText(out io.Writer, r report) error {
	var b bytes.Buffer
	m := r.Summary
	fmt.Fprintf(&b, "%s | %s | original FIT\n", r.Start.Format("2006-01-02 15:04:05 UTC"), r.Sport)
	fmt.Fprintf(&b, "%s | timer %s / elapsed %.1fs | %s | HR %s | power %s | gain/loss %s / %s\n",
		number(m.Distance, 0.001, "%.2f km"), number(m.Timer, 1, "%.1fs"), m.Elapsed,
		pace(m.Pace), number(m.HR, 1, "%.0f bpm"), number(m.Power, 1, "%.0f W"),
		number(m.Ascent, 1, "%.1f m"), number(m.Descent, 1, "%.1f m"))
	fmt.Fprintf(&b, "Records: %d | gaps >10s: %d | rejected speed/altitude spans: %d/%d | timer mapped: %t\n",
		r.Quality.Records, r.Quality.Gaps, r.Quality.SpeedOutliers, r.Quality.AltitudeSpikes, r.Quality.TimerMapped)
	if len(r.Segments) > 0 {
		writeRows(&b, "Explicit segments (estimated from samples)", r.Segments)
	} else if len(r.Laps) > 0 {
		writeRows(&b, "FIT laps (workout indices are zero-based; one step can span laps)", r.Laps)
	}
	if d := r.Drift; d != nil {
		fmt.Fprintf(&b, "\nSteady %s/HR drift (%.1f-%.1fs elapsed): ", d.Metric, d.Block.Start, d.Block.End)
		if d.Percent != nil {
			fmt.Fprintf(&b, "%+.1f%% efficiency drop (positive means lower output per bpm)\n", *d.Percent)
		} else {
			fmt.Fprintf(&b, "unavailable - %s\n", d.Reason)
		}
		outputFormat := "%.2f m/s"
		if d.Metric == "power" {
			outputFormat = "%.0f W"
		}
		for i, h := range d.Halves {
			fmt.Fprintf(&b, "  Half %d (%.1f-%.1fs elapsed): %s, %s, %.0f%% paired coverage, elevation range %s, net grade %s\n",
				i+1, h.Bounds.Start, h.Bounds.End, number(h.Output, 1, outputFormat), number(h.HR, 1, "%.1f bpm"),
				h.Coverage*100, number(h.Range, 1, "%.1f m"), number(h.NetGrade, 1, "%+.2f%%"))
		}
	}
	for _, warning := range r.Warnings {
		fmt.Fprintf(&b, "Warning: %s\n", warning)
	}
	_, err := b.WriteTo(out)
	return err
}

func writeRows(out *bytes.Buffer, title string, rows []segment) {
	fmt.Fprintf(out, "\n%s\n", title)
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "#\tKind / step\tElapsed bounds\tTimer\tDistance\tPace\tHR\tPower\t+/- m\tCoverage D/HR/W")
	const maxRows = 18
	for _, row := range rows[:min(len(rows), maxRows)] {
		kind := row.Kind
		if row.Source == "fit_workout_lap" && row.WorkoutStep != nil {
			kind += fmt.Sprintf(" / %d", *row.WorkoutStep)
		}
		if row.Label != "" {
			kind += " " + row.Label
		}
		m := row.Metrics
		coverage := "-"
		if row.Coverage != nil {
			c := row.Coverage
			coverage = fmt.Sprintf("%.0f/%.0f/%.0f%%", c.Distance*100, c.HR*100, c.Power*100)
		}
		fmt.Fprintf(w, "%d\t%s\t%.1f-%.1fs\t%s\t%s\t%s\t%s\t%s\t%s/%s\t%s\n",
			row.Number, kind, row.Bounds.Start, row.Bounds.End, number(m.Timer, 1, "%.1fs"),
			number(m.Distance, 1, "%.0f m"), pace(m.Pace), number(m.HR, 1, "%.0f"),
			number(m.Power, 1, "%.0f"), number(m.Ascent, 1, "%.1f"), number(m.Descent, 1, "%.1f"), coverage)
	}
	w.Flush()
	if len(rows) > maxRows {
		fmt.Fprintf(out, "%d more rows; use --format json for all rows.\n", len(rows)-maxRows)
	}
}

func number(value *float64, scale float64, pattern string) string {
	if value == nil {
		return "-"
	}
	return fmt.Sprintf(pattern, *value*scale)
}

func pace(value *float64) string {
	if value == nil {
		return "-"
	}
	seconds := int(math.Round(*value))
	return fmt.Sprintf("%d:%02d/km", seconds/60, seconds%60)
}
