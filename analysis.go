package main

import (
	"fmt"
	"math"
	"time"
)

const (
	maxSampleGap = 10
	minCoverage  = 0.90
	maxRunSpeed  = 12 // m/s; larger sample-to-sample changes are not credible for this analysis.
)

type metrics struct {
	Elapsed  float64  `json:"elapsed_s"`
	Timer    *float64 `json:"timer_s"`
	Distance *float64 `json:"distance_m"`
	Pace     *float64 `json:"pace_s_per_km"`
	HR       *float64 `json:"avg_hr_bpm"`
	Power    *float64 `json:"avg_power_w"`
	Ascent   *float64 `json:"ascent_m"`
	Descent  *float64 `json:"descent_m"`
}

func (m *metrics) setPace() {
	if m.Timer != nil && m.Distance != nil && *m.Distance > 0 && *m.Timer > 0 {
		m.Pace = available(*m.Timer * 1000 / *m.Distance)
	}
}

type segment struct {
	Number      int       `json:"number"`
	Label       string    `json:"label,omitempty"`
	Kind        string    `json:"kind"`
	Source      string    `json:"source"`
	Trigger     string    `json:"lap_trigger,omitempty"`
	Intensity   string    `json:"fit_intensity,omitempty"`
	WorkoutStep *uint16   `json:"workout_step_index,omitempty"`
	Bounds      window    `json:"bounds"`
	Metrics     metrics   `json:"metrics"`
	Coverage    *coverage `json:"sample_coverage,omitempty"`
}

type coverage struct {
	Distance float64 `json:"distance_fraction"`
	HR       float64 `json:"hr_fraction"`
	Power    float64 `json:"power_fraction"`
}

type segmentRequest struct {
	Label string `json:"label"`
	Kind  string `json:"kind"`
	window
}

type report struct {
	Version  int       `json:"schema_version"`
	Source   string    `json:"source"`
	Start    time.Time `json:"start_utc"`
	Sport    string    `json:"sport"`
	Summary  metrics   `json:"summary"`
	Laps     []segment `json:"laps"`
	Segments []segment `json:"segments,omitempty"`
	Drift    *drift    `json:"drift,omitempty"`
	Quality  quality   `json:"sample_quality"`
	Warnings []string  `json:"warnings,omitempty"`
}

type quality struct {
	Records        int  `json:"records"`
	Gaps           int  `json:"gaps_over_10s"`
	SpeedOutliers  int  `json:"rejected_speed_spans"`
	AltitudeSpikes int  `json:"rejected_altitude_spans"`
	TimerMapped    bool `json:"timer_mapped"`
}

type drift struct {
	Metric  string      `json:"metric"`
	Block   window      `json:"bounds"`
	Reason  string      `json:"skipped_reason,omitempty"`
	Halves  []driftHalf `json:"halves,omitempty"`
	Percent *float64    `json:"efficiency_drop_pct"`
}

type driftHalf struct {
	Bounds    window   `json:"bounds"`
	Timer     float64  `json:"timer_s"`
	Coverage  float64  `json:"paired_coverage_fraction"`
	HR        *float64 `json:"paired_avg_hr_bpm"`
	Output    *float64 `json:"paired_avg_output"`
	Elevation float64  `json:"elevation_coverage_fraction"`
	Range     *float64 `json:"elevation_range_m"`
	NetGrade  *float64 `json:"net_grade_pct"`
	Speed     float64  `json:"speed_coverage_fraction"`
}

type span struct {
	window
	distance, speed, hr, power float64
	startAltitude, endAltitude float64
}

func analyze(r run, requests []segmentRequest, steady *window, output string) (report, error) {
	result := report{
		Version: 1, Source: "original_fit", Start: r.start, Sport: r.sport, Summary: r.summary,
		Laps: r.laps, Warnings: r.warnings,
	}
	spans, resultQuality := makeSpans(r)
	result.Quality = resultQuality
	if len(spans) == 0 {
		result.Warnings = append(result.Warnings, "No usable timed record spans; FIT summary and laps may still be available.")
	}
	if resultQuality.Gaps > 0 || resultQuality.SpeedOutliers > 0 || resultQuality.AltitudeSpikes > 0 {
		result.Warnings = append(result.Warnings, "Long gaps and implausible sample changes were excluded from affected calculations.")
	}
	for i, req := range requests {
		if !validWindow(req.window, r.summary.Elapsed) || (i > 0 && req.Start < requests[i-1].End) {
			return report{}, fmt.Errorf("segment %d must be ordered, non-overlapping, and within run elapsed time", i+1)
		}
		result.Segments = append(result.Segments, summarizeSegment(r, spans, i+1, req))
	}
	if steady != nil {
		if !validWindow(*steady, r.summary.Elapsed) {
			return report{}, fmt.Errorf("steady block must be within run elapsed time")
		}
		result.Drift = measureDrift(r, spans, *steady, output)
	}
	return result, nil
}

func validWindow(w window, elapsed float64) bool {
	return w.Start >= 0 && w.End > w.Start && w.End <= elapsed
}

func makeSpans(r run) ([]span, quality) {
	q := quality{Records: len(r.samples), TimerMapped: !r.timerUnmapped}
	if r.timerUnmapped {
		return nil, q
	}
	spans := make([]span, 0, len(r.samples))
	nextPause := 0
	for i := 1; i < len(r.samples); i++ {
		a, b := r.samples[i-1], r.samples[i]
		full := window{a.at, b.at}
		w := window{a.at, min(b.at, r.summary.Elapsed)}
		if w.duration() <= 0 {
			continue
		}
		for nextPause < len(r.pauses) && r.pauses[nextPause].End <= w.Start {
			nextPause++
		}
		if nextPause < len(r.pauses) && w.overlap(r.pauses[nextPause]) > 0 {
			continue // Can't attribute distance or sensor changes across the pause boundary.
		}
		if full.duration() > maxSampleGap {
			q.Gaps++
			continue
		}
		distance := b.distance - a.distance
		speed := distance / full.duration()
		if math.IsNaN(speed) {
			speed = (a.speed + b.speed) / 2
		}
		if speed < 0 || speed > maxRunSpeed {
			speed, distance = math.NaN(), math.NaN()
			q.SpeedOutliers++
		}
		altA, altB := a.altitude, b.altitude
		if math.Abs(altB-altA)/full.duration() > 3 {
			altA, altB = math.NaN(), math.NaN()
			q.AltitudeSpikes++
		}
		fraction := w.duration() / full.duration()
		spans = append(spans, span{
			window: w, distance: distance * fraction, speed: speed, hr: (a.hr + b.hr) / 2,
			power: (a.power + b.power) / 2, startAltitude: altA, endAltitude: altA + (altB-altA)*fraction,
		})
	}
	return spans, q
}

type weighted struct {
	sum, seconds float64
}

func (v *weighted) add(value, seconds float64) {
	if !math.IsNaN(value) {
		v.sum += value * seconds
		v.seconds += seconds
	}
}

func (v weighted) average() *float64 {
	return available(v.sum / v.seconds)
}

func summarizeSegment(r run, spans []span, number int, req segmentRequest) segment {
	row := segment{
		Number: number, Label: req.Label, Kind: req.Kind, Source: "elapsed_bounds", Bounds: req.window,
		Metrics: metrics{Elapsed: req.duration()},
	}
	if r.timerUnmapped {
		return row
	}
	timer := req.duration() - pausedTime(req.window, r.pauses)
	row.Metrics.Timer = &timer
	if timer == 0 {
		return row
	}
	var distance, hr, power weighted
	for _, s := range spans {
		seconds := req.overlap(s.window)
		if seconds <= 0 {
			continue
		}
		distance.add(s.distance/s.duration(), seconds)
		hr.add(s.hr, seconds)
		power.add(s.power, seconds)
	}
	row.Coverage = &coverage{distance.seconds / timer, hr.seconds / timer, power.seconds / timer}
	// Do not treat unsampled distance as zero or extrapolate unseen distance.
	if row.Coverage.Distance >= 1-1e-9 {
		row.Metrics.Distance = available(distance.sum)
	}
	if row.Coverage.HR >= minCoverage {
		row.Metrics.HR = hr.average()
	}
	if row.Coverage.Power >= minCoverage {
		row.Metrics.Power = power.average()
	}
	row.Metrics.setPace()
	return row
}

func measureDrift(r run, spans []span, block window, output string) *drift {
	result := &drift{Metric: output, Block: block}
	skip := func(reason string) *drift {
		result.Reason = reason
		return result
	}
	if r.timerUnmapped {
		return skip("Timer events could not be reconciled with the FIT summary.")
	}
	pause := pausedTime(block, r.pauses)
	timer := block.duration() - pause
	if timer < 20*60 {
		return skip("Need at least 20 minutes of timer time after warm-up.")
	}
	if pause >= 5 {
		return skip("Steady block includes at least five seconds of recorded pauses.")
	}
	if r.trail {
		return skip("Trail footing and terrain confound a steady-block drift estimate.")
	}
	for _, lap := range r.laps {
		if lap.Kind == "recovery" && block.overlap(lap.Bounds) >= 15 {
			return skip("Steady block includes a recorded recovery or rest lap.")
		}
	}
	// If there are brief mapped pauses, move the split to equal timer time.
	middle := block.Start + timer/2
	for _, p := range r.pauses {
		if p.End > block.Start && p.Start <= middle {
			middle += block.overlap(p)
		}
	}
	first := summarizeHalf(spans, window{block.Start, middle}, timer/2, output)
	second := summarizeHalf(spans, window{middle, block.End}, timer/2, output)
	result.Halves = []driftHalf{first.report, second.report}
	if first.stopped+second.stopped >= 5 {
		return skip("Steady block includes at least five seconds below 1 m/s.")
	}
	a, b := first.report, second.report
	if a.Coverage < minCoverage || b.Coverage < minCoverage {
		return skip("Need paired heart rate and positive output covering at least 90% of each half.")
	}
	if a.Speed < minCoverage || b.Speed < minCoverage {
		return skip("Insufficient speed coverage to screen the steady block for stops.")
	}
	if !r.treadmill && (a.NetGrade == nil || b.NetGrade == nil) {
		return skip("Insufficient outdoor elevation or distance coverage to check terrain.")
	}
	if !r.treadmill && (*a.Range > 30 || *b.Range > 30 || math.Abs(*a.NetGrade-*b.NetGrade) > 0.5) {
		return skip("Elevation varies too much between or within the two halves.")
	}
	efficiency1, efficiency2 := *a.Output / *a.HR, *b.Output / *b.HR
	result.Percent = available(100 * (1 - efficiency2/efficiency1))
	return result
}

type half struct {
	report                 driftHalf
	stopped                float64
	low, high, net         float64
	distance, distanceTime float64
}

func summarizeHalf(spans []span, w window, timer float64, output string) half {
	h := half{report: driftHalf{Bounds: w, Timer: timer}, low: math.Inf(1), high: math.Inf(-1)}
	var work, hr weighted
	var altitudeSeconds, speedSeconds float64
	for _, s := range spans {
		seconds := w.overlap(s.window)
		if seconds <= 0 {
			continue
		}
		if s.speed < 1 {
			h.stopped += seconds
		}
		if !math.IsNaN(s.speed) {
			speedSeconds += seconds
		}
		v := s.speed
		if output == "power" {
			v = s.power
		}
		if v > 0 && s.hr > 0 {
			work.add(v, seconds)
			hr.add(s.hr, seconds)
		}
		if !math.IsNaN(s.distance) {
			h.distance += s.distance * seconds / s.duration()
			h.distanceTime += seconds
		}
		if !math.IsNaN(s.startAltitude) && !math.IsNaN(s.endAltitude) {
			slope := (s.endAltitude - s.startAltitude) / s.duration()
			a := s.startAltitude + slope*(max(w.Start, s.Start)-s.Start)
			b := a + slope*seconds
			h.low, h.high = min(h.low, a, b), max(h.high, a, b)
			h.net += b - a
			altitudeSeconds += seconds
		}
	}
	h.report.Coverage = work.seconds / timer
	h.report.Output, h.report.HR = work.average(), hr.average()
	h.report.Elevation = altitudeSeconds / timer
	h.report.Range = available(h.high - h.low)
	h.report.Speed = speedSeconds / timer
	if h.report.Elevation >= minCoverage && h.distanceTime/timer >= minCoverage && h.distance > 0 {
		h.report.NetGrade = available(100 * h.net / h.distance)
	}
	return h
}
