---
name: fit-run-analysis
description: Analyze one completed run from an original FIT file for pacing, workout execution, terrain, or steady-block heart-rate drift.
---

# FIT run analysis

Use `runfit` from the matching release of https://github.com/m4rcs/fit-run-analysis. The skill installer only
installs these instructions. The binary must already be on the runner's PATH or supplied by absolute path. It reads
one running session per invocation. When asked to compare several runs, analyze each separately and compare only
measurements collected under comparable conditions.

1. Establish which run and what question to answer. Use an existing local FIT file when available. If the user asks for
   a Garmin activity and a configured tool can download its original FIT, resolve the activity ID, download it to a
   fresh scratch directory, and check that the resulting file is readable in the shell. If the tool is missing, the
   match is ambiguous, or the file is inaccessible, ask for the original FIT or a reachable file path. Do not query
   unrelated activities or send raw files or coordinates elsewhere.
2. Run `runfit analyze "/path/to/activity.fit"` with the actual path quoted for the current shell. Use `--format json`
   for exact values or additional rows. If `runfit` is missing, point the user to the project's install instructions.
   If the agent cannot run local commands, ask for the resulting text or JSON report so the analysis can continue.
   Read workout-step indexes alongside lap triggers: a workout step can span several laps, and ordinary laps do not
   establish intervals.
   For known elapsed boundaries, `--segments FILE` takes a JSON array with `start_s`, `end_s`, `kind`, and optional
   `label`. Kinds are `warmup`, `work`, `recovery`, `cooldown`, and `split`. Include pauses in the elapsed clock.
3. Use `--steady START:END` only for a suitable steady block following warm-up. The default compares speed per bpm;
   `--drift-metric power` uses recorded watts per bpm. Confirm comparable route, conditions, and treadmill settings where
   relevant. Report why the calculation was skipped when the tool finds insufficient evidence. Drift on one run alone
   does not establish a fitness, fatigue, or readiness change.
4. Lead with the answer and cite the run date and the key split or comparison. Distinguish original FIT measurements
   from later service-side edits and from the runner's recollection. Mention the limitation that matters, and offer a
   training implication only when supported. Keep missing values unknown.
