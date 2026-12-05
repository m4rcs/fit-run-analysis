package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCLIEndToEnd(t *testing.T) {
	path := writeFixture(t, encodeActivity(t, testActivity()))
	requests := writeFixture(t, []byte(`[{"label":"rep\u000a\u2603","kind":"work","start_s":1,"end_s":4}]`))
	var out, stderr bytes.Buffer
	if code := runCLI([]string{"analyze", path, "--format", "json", "--segments", requests}, &out, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	var r report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Version != 1 || r.Source != "original_fit" || len(r.Laps) != 2 || len(r.Segments) != 1 ||
		r.Segments[0].Label != "rep??" || r.Segments[0].Source != "elapsed_bounds" || r.Laps[0].Metrics.HR != nil {
		t.Fatalf("unexpected JSON output: %s", &out)
	}
	near(t, r.Segments[0].Metrics.Distance, 9)
	near(t, r.Segments[0].Metrics.HR, 140)
	for _, needle := range []string{"latitude", "longitude", "input"} {
		if strings.Contains(out.String(), needle) {
			t.Fatalf("report leaked %q", needle)
		}
	}
	out.Reset()
	if err := analyzeCLI([]string{"--steady", "0:8", path}, &out); err != nil ||
		!strings.Contains(out.String(), "work / 0") || !strings.Contains(out.String(), "recovery / 1") ||
		!strings.Contains(out.String(), "20 minutes") || !strings.Contains(out.String(), "gain/loss 1.2 m / 0.0 m") {
		t.Fatalf("unexpected text: %s, %v", &out, err)
	}
}

func TestCLIValidation(t *testing.T) {
	fitPath := writeFixture(t, encodeActivity(t, testActivity()))
	for _, tc := range []struct {
		args []string
		want string
		code int
	}{
		{nil, "Usage:", 2},
		{[]string{"other"}, "Usage:", 2},
		{[]string{"--help"}, "Usage:", 0},
		{[]string{"analyze", "-h"}, "Usage:", 0},
		{[]string{"analyze"}, "exactly one", 1},
		{[]string{"analyze", fitPath, fitPath}, "exactly one", 1},
		{[]string{"analyze", "--format", "csv", fitPath}, "format must be", 1},
		{[]string{"analyze", "--drift-metric", "pace", fitPath}, "metric must be", 1},
		{[]string{"analyze", "--drift-metric", "power", fitPath}, "requires --steady", 1},
		{[]string{"analyze", "--steady", "0:9", fitPath}, "within run", 1},
		{[]string{"analyze", "--steady", "NaN:200", fitPath}, "start:end", 1},
		{[]string{"analyze", "--unknown", fitPath}, "flag provided", 1},
		{[]string{"analyze", "--segments", "missing.json", fitPath}, "missing.json", 1},
		{[]string{"analyze", fitPath + ".missing"}, ".missing", 1},
		{[]string{"analyze", filepath.Dir(fitPath)}, "regular file", 1},
		{[]string{"analyze", writeFixture(t, []byte("not a FIT"))}, "decode FIT", 1},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var combined bytes.Buffer
			if got := runCLI(tc.args, &combined, &combined); got != tc.code || !strings.Contains(combined.String(), tc.want) {
				t.Fatalf("got status %d and %q, want %d with %q", got, combined.String(), tc.code, tc.want)
			}
		})
	}
}

func TestSegmentFileValidation(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`{}`, "decode segments"},
		{`[{"start_s":0,"end_s":1,"kind":"work","foo":1}]`, "unknown field"},
		{`[{"start_s":0,"end_s":1,"kind":"work"}] []`, "one JSON array"},
		{`[]`, "1 to 100"},
		{`[{"start_s":0,"end_s":1,"kind":"float"}]`, "kind must be"},
		{`[{"start_s":null,"end_s":1,"kind":"work"}]`, "valid start_s"},
		{`[{"start_s":0,"kind":"work"}]`, "valid start_s"},
		{`[{"start_s":1,"end_s":1,"kind":"work"}]`, "valid start_s"},
		{`[{"label":"` + strings.Repeat("x", 81) + `","start_s":0,"end_s":1,"kind":"work"}]`, "at most 80"},
		{strings.Repeat(" ", 65537), "no larger than"},
	} {
		if _, err := loadSegments(writeFixture(t, []byte(tc.input))); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("got %v, want %q", err, tc.want)
		}
	}
}

func TestTextBoundsAndCoverage(t *testing.T) {
	r := report{
		Start: testStart, Segments: make([]segment, 20),
		Drift:    &drift{Metric: "power", Percent: available(4.5), Halves: []driftHalf{{Output: available(280), Coverage: 0.95}}},
		Warnings: []string{"quality issue"},
	}
	r.Segments[0] = segment{Label: "Rep 1", Coverage: &coverage{1, 0.95, 0.9}}
	var out bytes.Buffer
	if err := writeText(&out, r); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"Rep 1", "100/95/90%", "2 more rows", "+4.5%", "280 W", "95% paired", "quality issue"} {
		if !strings.Contains(out.String(), text) {
			t.Fatalf("missing %q:\n%s", text, &out)
		}
	}
	r.Drift.Metric = "speed"
	r.Drift.Halves[0].Output = available(3.21)
	out.Reset()
	if err := writeText(&out, r); err != nil || !strings.Contains(out.String(), "3.21 m/s") {
		t.Fatalf("speed units: %s, %v", &out, err)
	}
}

type rejectWriter struct{}

func (rejectWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestOutputWriteError(t *testing.T) {
	path := writeFixture(t, encodeActivity(t, testActivity()))
	for _, format := range []string{"text", "json"} {
		if err := analyzeCLI([]string{"--format", format, path}, rejectWriter{}); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("%s: got %v, want write error", format, err)
		}
	}
}
