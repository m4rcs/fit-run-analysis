# FIT run analysis

`runfit` turns the original FIT for one completed run into a compact report without sending the file or GPS
coordinates anywhere. It accepts one running session, including treadmill and trail. The optional OpenCode skill
helps interpret the report. It works with a local file and needs no Garmin account; a configured Garmin MCP is
only needed if you want to fetch an activity directly from Garmin.

## Install

Download the archive for your platform and `SHA256SUMS` from
[GitHub Releases](https://github.com/m4rcs/fit-run-analysis/releases). Archives are available for Linux and macOS,
on AMD64 and ARM64. In the download directory, verify the checksum and install the binary and skill. For example,
on Apple Silicon:

```bash
(
  set -euo pipefail
  asset=runfit-darwin-arm64.tar.gz
  grep -F "  $asset" SHA256SUMS | shasum -a 256 -c
  unpacked="$(mktemp -d)"
  trap 'rm -rf -- "$unpacked"' EXIT
  tar -xzf "$asset" -C "$unpacked" runfit SKILL.md
  bin_dir="$HOME/.local/bin"
  skill_dir="${XDG_CONFIG_HOME:-$HOME/.config}/opencode/skills/fit-run-analysis"
  install -d "$bin_dir" "$skill_dir"
  install -m 755 "$unpacked/runfit" "$bin_dir/runfit"
  install -m 644 "$unpacked/SKILL.md" "$skill_dir/SKILL.md"
)
```

Make sure `$HOME/.local/bin` is on the OpenCode process's `PATH` and invoke `@fit-run-analysis` with the FIT path.
For a project-only install, put `SKILL.md` in that project's `.opencode/skills/fit-run-analysis/`.

## Usage

```bash
runfit analyze /path/to/activity.fit
runfit analyze --format json --segments /path/to/segments.json /path/to/activity.fit
runfit analyze --steady 600:2100 --drift-metric power /path/to/activity.fit
```

The CLI has no network access or account configuration. Chain one invocation per run when comparing several runs.

## Build from source

From the repository root:

```bash
mise install go
CGO_ENABLED=0 mise exec -- go build -trimpath -o runfit .
mise exec -- go test -race -cover ./...
```

`mise exec -- bash scripts/package-release.sh dist` builds all release archives and their SHA256 checksums.

## Boundaries and interpretation

- **FIT summary and laps:** Use recorded distance, timer time (which excludes timer pauses), elapsed time, HR, power,
  and ascent/descent when present. Pace is timer seconds per km, not moving pace. Workout-step metadata is kept
  separately from lap triggers and intensity; an ordinary lap may contain all or part of a rep, or no rep at all.
  Active laps need evidence of a structured workout to be marked `work`. FIT lap start timestamps are rounded to
  seconds and can differ slightly from adjacent lap bounds. Original device records may differ from later Connect
  edits.
- **Explicit segments:** Provide ordered, non-overlapping elapsed-second bounds relative to FIT session start,
  including pauses. The source is reported as `elapsed_bounds`. Estimates use time-weighted readings between adjacent
  records no more than 10 seconds apart and skip spans crossing pauses. Distance is omitted if coverage is incomplete;
  HR/power require 90% coverage. Ascent/descent are available from FIT lap summaries, not estimated for arbitrary
  segments. Native enhanced speed/elevation take priority over legacy fields. Packed speed/distance and developer-only
  sensor fields are not expanded into analysis inputs.
- **Steady block:** Supply elapsed-second bounds with `--steady start:end` after warm-up. Use at least 20 minutes of
  timer time. Each half uses matched, time-weighted positive output and HR samples, with at least 90% paired coverage.
  `speed` uses distance deltas with recorded speed as a fallback when a delta is unavailable; `power` uses recorded
  watts. The result is `100 * (1 - second_efficiency / first_efficiency)`, where efficiency is output per bpm. Positive
  means lower efficiency in the second half.
- **Drift guards:** Skip trail-coded runs, blocks overlapping recovery laps (at least 15 seconds), blocks with at least
  five seconds paused or below 1 m/s, and insufficient speed coverage. Outdoor halves also need 90% elevation and
  distance coverage, elevation ranges of at most 30 m each, and a net grade difference of at most 0.5 percentage
  points. These are conservative screens, not terrain correction or a guarantee of comparable conditions. Confirm
  effort, route, weather and treadmill settings independently. If FIT timer events cannot reconcile with summary timer
  time within two seconds, sample-based results are withheld.

`--segments` expects an array of 1 to 100 objects with `start_s`, `end_s`, `kind` and optional `label`. Kinds are
`warmup`, `work`, `recovery`, `cooldown` and `split`:

```json
[
  { "label": "Rep 1", "kind": "work", "start_s": 720, "end_s": 900 },
  { "label": "Jog", "kind": "recovery", "start_s": 900, "end_s": 1020 }
]
```

Text shows up to 18 rows. JSON includes all FIT laps and requested segments, nullable measurements, coverage fractions,
drift eligibility or skip reason when requested, and `schema_version`. Neither includes the GPS track or the raw sample
stream.
