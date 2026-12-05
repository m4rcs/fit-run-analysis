package main

import (
	"math"
	"strings"
	"testing"
)

func near(t *testing.T, value *float64, want float64) {
	t.Helper()
	if value == nil || math.IsNaN(*value) || math.Abs(*value-want) > 1e-8 {
		t.Fatalf("got %v, want %.9f", orMissing(value), want)
	}
}

func TestSegmentsUseDurationWeightsAndPauseBounds(t *testing.T) {
	r := run{
		summary: metrics{Elapsed: 10}, pauses: []window{{4, 6}},
		samples: []sample{
			{at: 0, distance: 0, hr: 100, power: 200, altitude: 100},
			{at: 1, distance: 3, hr: 120, power: 220, altitude: 100},
			{at: 4, distance: 12, hr: 140, power: 240, altitude: 100},
			{at: 6, distance: 12, hr: 140, power: 240, altitude: 100},
			{at: 10, distance: 20, hr: 130, power: 210, altitude: 100},
		},
	}
	requests := []segmentRequest{
		{Label: "Rep", Kind: "work", window: window{0.5, 4}},
		{Kind: "recovery", window: window{4, 6}},
		{Kind: "split", window: window{6, 9.5}},
	}
	out, err := analyze(r, requests, nil, "speed")
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := out.Segments[0], out.Segments[1], out.Segments[2]
	near(t, a.Metrics.Timer, 3.5)
	near(t, a.Metrics.Distance, 10.5)
	near(t, a.Metrics.Pace, 1000.0/3)
	near(t, a.Metrics.HR, (110*0.5+130*3)/3.5)
	near(t, a.Metrics.Power, (210*0.5+230*3)/3.5)
	near(t, b.Metrics.Timer, 0)
	if b.Metrics.Distance != nil || b.Coverage != nil {
		t.Fatal("paused time represented as sampled distance")
	}
	near(t, c.Metrics.Distance, 7)
	if a.Coverage.HR != 1 || out.Quality.Gaps > 0 {
		t.Fatalf("unexpected coverage %+v %+v", a.Coverage, out.Quality)
	}
}

func TestSampleQualityAndMissingMetrics(t *testing.T) {
	missing := math.NaN()
	r := run{
		summary: metrics{Elapsed: 24},
		samples: []sample{
			{at: 0, distance: 0, speed: 3, hr: 140, power: 200, altitude: 100},
			{at: 1, distance: 100, speed: 3, hr: 140, power: 200, altitude: 110},
			{at: 2, distance: 101, speed: 3, hr: missing, power: missing},
			{at: 15, distance: 138, speed: 3, hr: 140, power: 200},
			{at: 24.5, distance: missing, speed: 3, hr: 140, power: 200},
			{at: 25, distance: missing},
		},
	}
	q := []segmentRequest{{Kind: "split", window: window{0, 24}}}
	report, err := analyze(r, q, nil, "speed")
	if err != nil {
		t.Fatal(err)
	}
	if report.Quality.Gaps != 1 || report.Quality.SpeedOutliers != 1 || report.Quality.AltitudeSpikes != 2 ||
		len(report.Warnings) != 1 {
		t.Fatalf("quality: %+v, warnings: %v", report.Quality, report.Warnings)
	}
	row := report.Segments[0]
	if row.Metrics.Distance != nil || row.Metrics.Pace != nil || row.Metrics.Power != nil || row.Metrics.HR != nil {
		t.Fatalf("insufficient coverage must not produce measurements: %+v", row)
	}
	near(t, &row.Coverage.Distance, 1.0/24)
	near(t, &row.Coverage.HR, 10.0/24)
	spans, _ := makeSpans(r)
	near(t, &spans[len(spans)-1].speed, 3)
	r.timerUnmapped = true
	report, err = analyze(r, q, nil, "speed")
	if err != nil || report.Segments[0].Metrics.Timer != nil || len(report.Warnings) != 1 {
		t.Fatalf("unmapped: %+v, %v", report, err)
	}
}

func TestSteadyDriftUsesMatchedTime(t *testing.T) {
	r := run{summary: metrics{Elapsed: 1202}, pauses: []window{{100, 102}}, treadmill: true}
	spans := []span{
		{window: window{0, 100}, speed: 3, hr: 120, power: 240},
		{window: window{102, 602}, speed: 3.6, hr: 144, power: 276},
		{window: window{602, 1172}, speed: 3, hr: 150, power: 250},
		{window: window{1172, 1202}, speed: 3.5, hr: math.NaN(), power: 300},
	}
	for _, metric := range []string{"speed", "power"} {
		t.Run(metric, func(t *testing.T) {
			got := measureDrift(r, spans, window{0, 1202}, metric)
			if got.Reason != "" || got.Halves[0].Bounds.End != 602 || got.Halves[1].Timer != 600 {
				t.Fatalf("unexpected result %+v", got)
			}
			near(t, &got.Halves[1].Coverage, 0.95)
			near(t, got.Halves[0].HR, 140)
			near(t, got.Halves[1].HR, 150)
			if metric == "speed" {
				near(t, got.Percent, 20)
			} else {
				near(t, got.Percent, 100*(1-(250.0/150)/(270.0/140)))
			}
		})
	}
}

func TestDriftGuards(t *testing.T) {
	base := []span{
		{window: window{0, 600}, speed: 3, hr: 130, power: 250, distance: 1800, startAltitude: 100, endAltitude: 103},
		{window: window{600, 1200}, speed: 3, hr: 140, power: 250, distance: 1800, startAltitude: 103, endAltitude: 106},
	}
	for _, tc := range []struct {
		name, reason string
		change       func(*run, []span, *window)
	}{
		{"unmapped", "Timer events", func(r *run, _ []span, _ *window) { r.timerUnmapped = true }},
		{"short", "20 minutes", func(_ *run, _ []span, w *window) { w.Start = 1 }},
		{"paused", "recorded pauses", func(r *run, _ []span, w *window) { r.pauses = []window{{0, 5}}; w.End += 5 }},
		{"trail", "Trail footing", func(r *run, _ []span, _ *window) { r.trail = true }},
		{"recovery", "recovery or rest", func(r *run, _ []span, _ *window) {
			r.laps = []segment{{Kind: "recovery", Bounds: window{200, 220}}}
		}},
		{"stopped", "below 1 m/s", func(_ *run, s []span, _ *window) { s[0].speed = 0 }},
		{"HR coverage", "paired heart rate", func(_ *run, s []span, _ *window) { s[1].hr = math.NaN() }},
		{"stops unobserved", "speed coverage", func(_ *run, s []span, _ *window) { s[0].speed = math.NaN() }},
		{"elevation missing", "elevation or distance", func(_ *run, s []span, _ *window) { s[1].endAltitude = math.NaN() }},
		{"distance missing", "elevation or distance", func(_ *run, s []span, _ *window) { s[0].distance = math.NaN() }},
		{"range", "Elevation varies", func(_ *run, s []span, _ *window) { s[0].endAltitude = 135 }},
		{"grade", "Elevation varies", func(_ *run, s []span, _ *window) { s[1].endAltitude = 90 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := run{summary: metrics{Elapsed: 1200}}
			spans := append([]span(nil), base...)
			w := window{0, 1200}
			tc.change(&r, spans, &w)
			got := measureDrift(r, spans, w, "power")
			if got.Percent != nil || !strings.Contains(got.Reason, tc.reason) {
				t.Fatalf("unexpected drift result: %+v", got)
			}
		})
	}
	got := measureDrift(run{}, base, window{0, 1200}, "speed")
	near(t, got.Percent, 100*(1-130.0/140))
}

func TestInvalidAnalysisWindows(t *testing.T) {
	r := run{summary: metrics{Elapsed: 60}}
	for _, windows := range [][]window{
		{{-1, 10}}, {{5, 5}}, {{1, 61}}, {{10, 30}, {5, 10}}, {{0, 30}, {29, 40}},
	} {
		var requests []segmentRequest
		for _, w := range windows {
			requests = append(requests, segmentRequest{window: w})
		}
		if _, err := analyze(r, requests, nil, "speed"); err == nil {
			t.Fatalf("invalid segments accepted: %v", windows)
		}
	}
	if _, err := analyze(r, nil, &window{0, 61}, "speed"); err == nil {
		t.Fatal("out-of-session steady block accepted")
	}
}
