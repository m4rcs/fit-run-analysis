package main

import (
	"bytes"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/filedef"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
)

var testStart = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func testActivity() *filedef.Activity {
	a := filedef.NewActivity()
	a.FileId.TimeCreated = testStart
	s := mesgdef.NewSession(nil)
	s.StartTime = testStart
	s.Timestamp = testStart.Add(8 * time.Second)
	s.Sport = typedef.SportRunning
	s.SetTotalElapsedTimeScaled(8).SetTotalTimerTimeScaled(8).SetTotalDistanceScaled(24)
	s.AvgHeartRate, s.AvgPower, s.TotalAscent, s.TotalDescent = 140, 250, 1, 0
	s.SetTotalFractionalAscentScaled(0.25)
	a.Sessions = append(a.Sessions, s)
	for i, intensity := range []typedef.Intensity{typedef.IntensityActive, typedef.IntensityRecovery} {
		lap := mesgdef.NewLap(nil)
		lap.StartTime = testStart.Add(time.Duration(i*4) * time.Second)
		lap.Timestamp = lap.StartTime.Add(4 * time.Second)
		lap.SetTotalElapsedTimeScaled(4).SetTotalTimerTimeScaled(4).SetTotalDistanceScaled(12)
		lap.Intensity, lap.WktStepIndex, lap.LapTrigger = intensity, typedef.MessageIndex(i), typedef.LapTriggerTime
		a.Laps = append(a.Laps, lap)
	}
	for i := 0; i <= 8; i++ {
		r := mesgdef.NewRecord(nil)
		r.Timestamp = testStart.Add(time.Duration(i) * time.Second)
		r.SetDistanceScaled(float64(3 * i)).SetSpeedScaled(3).SetAltitudeScaled(110)
		r.SetEnhancedSpeedScaled(3.1).SetEnhancedAltitudeScaled(115)
		r.HeartRate, r.Power = 140, 250
		a.Records = append(a.Records, r)
	}
	return a
}

func encodeActivity(t *testing.T, a *filedef.Activity) []byte {
	t.Helper()
	fit := a.ToFIT(nil)
	var b bytes.Buffer
	if err := encoder.New(&b).Encode(&fit); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestDecodeFIT(t *testing.T) {
	raw := encodeActivity(t, testActivity())
	r, err := readFIT(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !r.start.Equal(testStart) || len(r.samples) != 9 || len(r.laps) != 2 || r.timerUnmapped {
		t.Fatalf("unexpected run: %+v", r)
	}
	near(t, r.summary.Pace, 1000.0/3)
	near(t, r.summary.Ascent, 1.25)
	near(t, r.summary.Descent, 0)
	if r.laps[0].Source != "fit_workout_lap" || r.laps[0].Kind != "work" || r.laps[1].Kind != "recovery" ||
		r.laps[0].Trigger != "time" || r.laps[0].Intensity != "active" {
		t.Fatalf("unexpected laps: %+v", r.laps)
	}
	if r.samples[0].speed != 3.1 || r.samples[0].altitude != 115 {
		t.Fatalf("expected enhanced fields: %+v", r.samples[0])
	}
	corrupt := bytes.Clone(raw)
	corrupt[len(corrupt)-1] ^= 0x80
	for name, input := range map[string][]byte{
		"not FIT": []byte("hello"), "truncated": raw[:len(raw)-1], "CRC": corrupt,
		"chained sessions": bytes.Join([][]byte{raw, raw}, nil), "trailing bytes": append(bytes.Clone(raw), 12, 1, 2),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := readFIT(bytes.NewReader(input)); err == nil {
				t.Fatal("invalid input was accepted")
			}
		})
	}
	fit := testActivity().ToFIT(nil)
	fit.Messages = fit.Messages[1:]
	var b bytes.Buffer
	if err := encoder.New(&b).Encode(&fit); err != nil {
		t.Fatal(err)
	}
	if _, err := readFIT(&b); err == nil || !strings.Contains(err.Error(), "file ID") {
		t.Fatalf("expected missing file ID error, got %v", err)
	}
}

func TestActivityValidation(t *testing.T) {
	for name, change := range map[string]func(*filedef.Activity){
		"wrong file kind": func(a *filedef.Activity) { a.FileId.Type = typedef.FileCourse },
		"no session":      func(a *filedef.Activity) { a.Sessions = nil },
		"two sessions":    func(a *filedef.Activity) { a.Sessions = append(a.Sessions, a.Sessions[0]) },
		"cycling":         func(a *filedef.Activity) { a.Sessions[0].Sport = typedef.SportCycling },
		"no start":        func(a *filedef.Activity) { a.Sessions[0].StartTime = time.Time{} },
		"no elapsed":      func(a *filedef.Activity) { a.Sessions[0].TotalElapsedTime = basetype.Uint32Invalid },
		"zero elapsed":    func(a *filedef.Activity) { a.Sessions[0].SetTotalElapsedTimeScaled(0) },
	} {
		t.Run(name, func(t *testing.T) {
			a := testActivity()
			change(a)
			if _, err := readActivity(a); err == nil {
				t.Fatal("expected invalid activity error")
			}
		})
	}
}

func TestMissingFITFieldsAndPlainAutoLaps(t *testing.T) {
	a := testActivity()
	a.Sessions[0].SubSport = typedef.SubSportTreadmill
	a.Sessions[0].TotalTimerTime = basetype.Uint32Invalid
	a.Sessions[0].AvgHeartRate = 0
	a.Sessions[0].AvgPower = basetype.Uint16Invalid
	a.Sessions[0].TotalAscent = basetype.Uint16Invalid
	a.Laps[0].Intensity = typedef.IntensityInterval
	a.Laps[0].LapTrigger = typedef.LapTriggerDistance
	a.Laps[1].WktStepIndex = a.Laps[0].WktStepIndex
	a.Laps[1].TotalElapsedTime = basetype.Uint32Invalid
	a.Records[0].EnhancedSpeed, a.Records[0].EnhancedAltitude = basetype.Uint32Invalid, basetype.Uint32Invalid
	a.Records[1].HeartRate = basetype.Uint8Invalid
	a.Records[2].Timestamp = a.Records[1].Timestamp
	a.Records[3].Timestamp = a.Records[0].Timestamp
	a.Records[4].Timestamp = time.Time{}
	r, err := readActivity(a)
	if err != nil {
		t.Fatal(err)
	}
	if !r.treadmill || r.sport != "treadmill" || !r.timerUnmapped || len(r.warnings) != 3 ||
		r.summary.HR != nil || r.summary.Power != nil || r.summary.Ascent != nil || r.summary.Pace != nil {
		t.Fatalf("unexpected missing data handling: %+v", r)
	}
	if len(r.laps) != 1 || r.laps[0].Kind != "lap" || r.laps[0].Source != "fit_lap" {
		t.Fatalf("auto lap treated as workout work: %+v", r.laps)
	}
	if r.samples[0].speed != 3 || r.samples[0].altitude != 110 || !math.IsNaN(r.samples[1].hr) {
		t.Fatalf("unexpected sample fallback: %+v", r.samples[:2])
	}
	a.Sessions[0].SubSport = typedef.SubSportTrail
	a.Sessions[0].SetTotalTimerTimeScaled(0)
	a.Laps[0].WktStepIndex = typedef.MessageIndexInvalid
	a.Laps[0].Intensity = typedef.IntensityWarmup
	r, err = readActivity(a)
	if err != nil || !r.trail || !r.timerUnmapped || r.laps[0].Kind != "warmup" || r.laps[0].WorkoutStep != nil {
		t.Fatalf("unexpected trail/warmup: %+v, %v", r, err)
	}
	a.Laps[0].Intensity = typedef.IntensityCooldown
	r, err = readActivity(a)
	if err != nil || r.laps[0].Kind != "cooldown" {
		t.Fatalf("unexpected cooldown: %+v, %v", r, err)
	}
}

func TestWorkoutDefinitionDoesNotTurnOpenStepIntoReps(t *testing.T) {
	a := testActivity()
	definition := mesgdef.NewWorkoutStep(nil)
	definition.MessageIndex, definition.Intensity = 0, typedef.IntensityActive
	a.WorkoutSteps = []*mesgdef.WorkoutStep{definition, mesgdef.NewWorkoutStep(nil)}
	for _, lap := range a.Laps {
		lap.WktStepIndex, lap.Intensity, lap.LapTrigger = 0, typedef.IntensityActive, typedef.LapTriggerDistance
	}
	r, err := readActivity(a)
	if err != nil || len(r.laps) != 2 || r.laps[0].Kind != "lap" || r.laps[1].Kind != "lap" {
		t.Fatalf("single open workout step must not produce interval reps: %+v, %v", r.laps, err)
	}
	definition.Intensity = typedef.IntensityInterval
	r, err = readActivity(a)
	if err != nil || r.laps[0].Kind != "work" || r.laps[0].Source != "fit_workout_lap" {
		t.Fatalf("explicit interval intensity should classify the lap: %+v, %v", r.laps, err)
	}
}

func TestTimerPauseReconciliation(t *testing.T) {
	event := func(at int, kind typedef.EventType) *mesgdef.Event {
		e := mesgdef.NewEvent(nil)
		e.Event, e.EventType, e.Timestamp = typedef.EventTimer, kind, testStart.Add(time.Duration(at)*time.Second)
		return e
	}
	nonTimer := event(1, typedef.EventTypeStop)
	nonTimer.Event = typedef.EventLap
	events := []*mesgdef.Event{
		event(8, typedef.EventTypeStopAll), event(0, typedef.EventTypeStart),
		event(4, typedef.EventTypeStart), event(2, typedef.EventTypeStopDisableAll),
		event(3, typedef.EventTypeStopDisable), event(6, typedef.EventTypeMarker), nonTimer,
		event(5, typedef.EventTypeStop), event(5, typedef.EventTypeStart),
	}
	a := testActivity()
	a.Events = events
	a.Sessions[0].SetTotalTimerTimeScaled(6)
	r, err := readActivity(a)
	if err != nil || r.timerUnmapped || len(r.pauses) != 1 || r.pauses[0] != (window{2, 4}) {
		t.Fatalf("timer mapping: %+v, %v", r, err)
	}
	pauses := timerPauses([]*mesgdef.Event{
		event(5, typedef.EventTypeStop), event(7, typedef.EventTypeStop),
	}, testStart, 8)
	if len(pauses) != 1 || pauses[0] != (window{5, 8}) {
		t.Fatalf("expected trailing pause, got %+v", pauses)
	}
}
