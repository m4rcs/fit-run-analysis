package main

import (
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/filedef"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/profile/untyped/mesgnum"
	"github.com/muktihari/fit/proto"
)

type window struct {
	Start float64 `json:"start_s"`
	End   float64 `json:"end_s"`
}

func (w window) duration() float64 { return w.End - w.Start }

func (w window) overlap(other window) float64 {
	return max(0, min(w.End, other.End)-max(w.Start, other.Start))
}

type sample struct {
	at, distance, speed, hr, power, altitude float64
}

type run struct {
	start         time.Time
	summary       metrics
	sport         string
	treadmill     bool
	trail         bool
	laps          []segment
	samples       []sample
	pauses        []window
	timerUnmapped bool
	warnings      []string
}

func readFIT(r io.Reader) (run, error) {
	// Component expansion can overwrite native enhanced speed/altitude with
	// lower-precision legacy fields when both are present.
	d := decoder.New(r, decoder.WithNoComponentExpansion())
	fit, err := d.Decode()
	if err != nil {
		return run{}, fmt.Errorf("decode FIT: %w", err)
	}
	if d.Next() {
		return run{}, fmt.Errorf("expected one FIT file; found another sequence or trailing data")
	}
	if !slices.ContainsFunc(fit.Messages, func(m proto.Message) bool { return m.Num == mesgnum.FileId }) {
		return run{}, fmt.Errorf("missing FIT file ID")
	}
	return readActivity(filedef.NewActivity(fit.Messages...))
}

func readActivity(a *filedef.Activity) (run, error) {
	if a.FileId.Type != typedef.FileActivity || len(a.Sessions) != 1 || a.Sessions[0].Sport != typedef.SportRunning {
		return run{}, fmt.Errorf("expected one running session in an activity FIT")
	}
	s := a.Sessions[0]
	elapsed := s.TotalElapsedTimeScaled()
	if s.StartTime.IsZero() || math.IsNaN(elapsed) || elapsed <= 0 {
		return run{}, fmt.Errorf("running session is missing a valid start or elapsed time")
	}
	r := run{
		start:     s.StartTime.UTC(),
		sport:     "running",
		treadmill: s.SubSport == typedef.SubSportTreadmill,
		trail:     s.SubSport == typedef.SubSportTrail,
		summary: metrics{
			Elapsed: elapsed, Timer: available(s.TotalTimerTimeScaled()), Distance: available(s.TotalDistanceScaled()),
			HR: positiveByte(s.AvgHeartRate), Power: unsigned16(s.AvgPower),
			Ascent:  elevation(s.TotalAscent, s.TotalFractionalAscentScaled()),
			Descent: elevation(s.TotalDescent, s.TotalFractionalDescentScaled()),
		},
	}
	if s.SubSport != typedef.SubSportInvalid && s.SubSport != typedef.SubSportGeneric {
		r.sport = s.SubSport.String()
	}
	r.summary.setPace()
	steps := make(map[uint16]typedef.Intensity)
	for _, step := range a.WorkoutSteps {
		if step.MessageIndex != typedef.MessageIndexInvalid {
			steps[stepNumber(step.MessageIndex)] = step.Intensity
		}
	}
	observedSteps := make(map[uint16]bool)
	for _, lap := range a.Laps {
		if lap.WktStepIndex != typedef.MessageIndexInvalid {
			observedSteps[stepNumber(lap.WktStepIndex)] = true
		}
	}
	badLaps := 0
	for i, lap := range a.Laps {
		row, ok := readLap(lap, r.start, elapsed, i+1, steps, len(observedSteps) > 1)
		if !ok {
			badLaps++
			continue
		}
		r.laps = append(r.laps, row)
	}
	if badLaps > 0 {
		r.warnings = append(r.warnings, fmt.Sprintf("Skipped %d FIT laps with invalid time bounds.", badLaps))
	}
	badRecords := 0
	for _, record := range a.Records {
		at := record.Timestamp.Sub(r.start).Seconds()
		if at < 0 || at > elapsed+1 || (len(r.samples) > 0 && at <= r.samples[len(r.samples)-1].at) {
			badRecords++
			continue
		}
		r.samples = append(r.samples, sample{
			at: at, distance: record.DistanceScaled(),
			speed:    prefer(record.EnhancedSpeedScaled(), record.SpeedScaled()),
			altitude: prefer(record.EnhancedAltitudeScaled(), record.AltitudeScaled()),
			hr:       orMissing(positiveByte(record.HeartRate)),
			power:    orMissing(unsigned16(record.Power)),
		})
	}
	if badRecords > 0 {
		r.warnings = append(r.warnings, fmt.Sprintf("Skipped %d duplicate, out-of-order, or out-of-session FIT records.", badRecords))
	}
	r.pauses = timerPauses(a.Events, r.start, elapsed)
	// FIT event timestamps are whole seconds; summary timer and elapsed times have subsecond precision.
	if r.summary.Timer == nil || *r.summary.Timer <= 0 ||
		math.Abs(elapsed-pausedTime(window{0, elapsed}, r.pauses)-*r.summary.Timer) > 2 {
		r.timerUnmapped = true
		r.warnings = append(r.warnings, "FIT timer events do not account for session timer time; sample-based results are unavailable.")
	}
	return r, nil
}

func stepNumber(index typedef.MessageIndex) uint16 { return uint16(index) & 0x0fff }

func readLap(lap *mesgdef.Lap, start time.Time, elapsed float64, number int, steps map[uint16]typedef.Intensity, multipleSteps bool) (segment, bool) {
	from := lap.StartTime.Sub(start).Seconds()
	duration := lap.TotalElapsedTimeScaled()
	// Start timestamps round to seconds independently of the precise lap duration.
	if from < 0 || from >= elapsed || math.IsNaN(duration) || duration <= 0 || from+duration > elapsed+2 {
		return segment{}, false
	}
	row := segment{
		Number: number, Source: "fit_lap", Kind: "lap", Bounds: window{from, min(from+duration, elapsed)},
		Metrics: metrics{
			Elapsed: duration, Timer: available(lap.TotalTimerTimeScaled()), Distance: available(lap.TotalDistanceScaled()),
			HR: positiveByte(lap.AvgHeartRate), Power: unsigned16(lap.AvgPower),
			Ascent:  elevation(lap.TotalAscent, lap.TotalFractionalAscentScaled()),
			Descent: elevation(lap.TotalDescent, lap.TotalFractionalDescentScaled()),
		},
	}
	intensity := lap.Intensity
	if lap.Intensity != typedef.IntensityInvalid {
		row.Intensity = lap.Intensity.String()
	}
	if lap.WktStepIndex != typedef.MessageIndexInvalid {
		step := stepNumber(lap.WktStepIndex)
		row.WorkoutStep = &step
		stepIntensity, defined := steps[step]
		if defined && stepIntensity != typedef.IntensityInvalid {
			intensity = stepIntensity
		}
		// Garmin can attach the same open "active" step to every auto lap.
		// A single open step does not make those laps interval repetitions.
		if multipleSteps || (defined && stepIntensity == typedef.IntensityInterval) {
			row.Source = "fit_workout_lap"
		}
	}
	switch intensity {
	case typedef.IntensityWarmup:
		row.Kind = "warmup"
	case typedef.IntensityCooldown:
		row.Kind = "cooldown"
	case typedef.IntensityRecovery, typedef.IntensityRest:
		row.Kind = "recovery"
	case typedef.IntensityActive, typedef.IntensityInterval:
		if row.Source == "fit_workout_lap" {
			row.Kind = "work"
		}
	}
	if lap.LapTrigger != typedef.LapTriggerInvalid {
		row.Trigger = lap.LapTrigger.String()
	}
	row.Metrics.setPace()
	return row, true
}

func timerPauses(events []*mesgdef.Event, start time.Time, elapsed float64) []window {
	type transition struct {
		at     float64
		active bool
	}
	var changes []transition
	for _, e := range events {
		if e.Event != typedef.EventTimer || e.Timestamp.IsZero() {
			continue
		}
		at := min(elapsed, max(0, e.Timestamp.Sub(start).Seconds()))
		switch e.EventType {
		case typedef.EventTypeStart:
			changes = append(changes, transition{at, true})
		case typedef.EventTypeStop, typedef.EventTypeStopAll, typedef.EventTypeStopDisable, typedef.EventTypeStopDisableAll:
			changes = append(changes, transition{at, false})
		}
	}
	slices.SortStableFunc(changes, func(a, b transition) int {
		switch {
		case a.at < b.at:
			return -1
		case a.at > b.at:
			return 1
		default:
			return 0
		}
	})
	var pauses []window
	active := true
	var stoppedAt float64
	for _, change := range changes {
		if change.active == active {
			continue
		}
		if !change.active {
			stoppedAt = change.at
		} else if change.at > stoppedAt {
			pauses = append(pauses, window{stoppedAt, change.at})
		}
		active = change.active
	}
	// A terminal stop within the last rounded second is the end of the run.
	if !active && elapsed-stoppedAt > 1 {
		pauses = append(pauses, window{stoppedAt, elapsed})
	}
	return pauses
}

func pausedTime(w window, pauses []window) float64 {
	var total float64
	for _, pause := range pauses {
		total += w.overlap(pause)
	}
	return total
}

func available(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

func orMissing(v *float64) float64 {
	if v == nil {
		return math.NaN()
	}
	return *v
}

func prefer(v, fallback float64) float64 {
	if math.IsNaN(v) {
		return fallback
	}
	return v
}

func positiveByte(v uint8) *float64 {
	if v == 0 || v == basetype.Uint8Invalid {
		return nil
	}
	return available(float64(v))
}

func unsigned16(v uint16) *float64 {
	if v == basetype.Uint16Invalid {
		return nil
	}
	return available(float64(v))
}

func elevation(whole uint16, fraction float64) *float64 {
	if whole == basetype.Uint16Invalid {
		return nil
	}
	return available(float64(whole) + prefer(fraction, 0))
}

func asciiLabel(text string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r > 126 {
			return '?'
		}
		return r
	}, text)
}
