# Demo studio

Drive every pane, sheet and control of Vani Apply from one command line and record demo videos, on invented
data only. The pieces: a separate demo app (`macos/scripts/demo-bundle.sh`), a Go tool (`cmd/vani-demo`) and
the wrapper `scripts/demo.sh`, which builds what is missing and forwards to the tool.

## Quick start

```sh
scripts/demo.sh up                    # build, seed a demo root, start the app in the background
scripts/demo.sh play quick-look       # watch a scenario
scripts/demo.sh record highlights     # <root>/out/highlights.mp4
scripts/demo.sh snap-all              # one picture of every surface
scripts/demo.sh down                  # quit the demo app
```

The first `up` builds the Swift app, which takes a few minutes. Later runs rebuild it only when something under
`macos/` is newer than the bundle (`build --rebuild` forces it), and then restart an app `demo.sh` itself
started, so a recording never shows the build before. One that somebody else started is left running and the
command refuses; `down` it first. The Go tools are built when a file that goes into them, here or in a sibling checkout, has changed; `build` always builds them. Outputs are in `build/demo/` (gitignored).

Run it from the main checkout. In a linked git worktree the sibling `replace` paths do not resolve, so set
`GOWORK` to a workspace file whose replaces are absolute.

## Safety model

- **A separate app.** `Vani Apply Demo.app` (`dev.vbcr.vani.apply.demo`) has no App Group entitlement. It
  runs in demo mode only when given `-VaniApplyDemo <root>` and the root is a private (0700) directory of
  yours holding the `.vani-demo` marker. Without one it exits; it never falls back to live data.
- **A throwaway root.** Config, ledger, answers and resumes are invented, links are under `example.com`.
  The default is `~/Library/Caches/VaniDemo/default`; `--root DIR` or `VANI_DEMO_ROOT` picks another.
  The control socket path must fit 103 bytes, so keep it short.
- **A stand-in `vani`.** The app's only CLI is a shim in the root: local commands go to the real `vani` with
  the network denied, paid and network commands get scripted answers, everything else is refused. Nothing
  is spent, no key is read (`VANI_NO_KEYCHAIN=1`), and no board or model is contacted.
- **Nothing leaves.** No Keychain, login item or notification changes; opening a link or revealing a file is
  swallowed and reported in `state`; exports go to `<root>/out` without a save panel.
- **No focus taken.** The app starts in the background. `--activate` (on `up` and `launch`) brings it forward.
- **No name in the picture.** In the demo app and in everything its shim replies, the root is written
  `~/Vani Demo` and your home folder `~`. Output of `vani-demo` itself, on your terminal, has the real paths.
- **Its own temporary files and settings.** Temporary files are under the root. The app's own settings (hidden
  duplicates and the like) are cleared at each start, so a video never begins from the last one's.
- **One demo app at a time.** Those settings are one set per Mac, whatever the root, so do not run two.
- **The clipboard is the real one.** No demo command copies anything, but a person who clicks a Copy button in the
  demo app replaces what is on the clipboard with invented text. Pasting into it brings in what is really there.
- `reset` deletes only a directory with a valid marker owned by you, and refuses while the app runs on it. It
  first stops a scripted pipeline run still going on the root, and deletes nothing if that does not end.
- The demo server, driver and recorder are not compiled into a Mac App Store build.

## Commands

`scripts/demo.sh`:

| Command | Does |
|---|---|
| `build [--rebuild]` | build `vani`, `vani-demo` and the app |
| `up [--reset] [--activate]` | build, set up the root, start the app |
| `record SCENARIO [--name N] [--speed N]` | start if needed, play and record (`record start\|stop\|status` go to `vani-demo`) |
| `record-all [--speed N]` | record every built-in scenario; fails naming those that did not record |
| `tour [--labs\|--all] [--name N] [--hold-ms N]` | record a tour generated from the catalog |
| `snap-all` | one picture of every surface |
| `down` | quit the app on the root |
| `check` | validate the scenarios and that together they show every surface (needs `jq`) |

Every other command goes to `vani-demo` unchanged. All take `--root DIR`, before or after the command, and
`--json`; `-h` after a command prints its arguments and starts nothing, and neither do `--dry-run` and `--print`.

| Command | Does |
|---|---|
| `setup [--reset] [--vani PATH]` / `reset` | create, reseed (`--reset` deletes the data and keeps `out/`) or delete the root with its recordings |
| `launch [--app PATH] [--activate]` / `quit` / `status` | the app |
| `catalog [--live]` | every surface, control, action and anchor |
| `show SURFACE [--job KEY]` / `dismiss [SURFACE]` | open and close |
| `set CONTROL VALUE [--typing-ms N]` / `act ACTION` / `select KEY\|INDEX` | interact |
| `scroll REGION top\|end\|0..1\|ANCHOR` / `window W H` / `appearance light\|dark\|system` | view |
| `caption TEXT` / `spotlight ANCHOR` / `cursor ANCHOR [--click]` / `clear` | annotate |
| `wait idle\|loaded\|surface [SURFACE]` | wait for the app |
| `snap NAME\|--all` / `record start NAME\|stop\|status` | capture |
| `play SCENARIO\|FILE [--record NAME] [--speed N] [--dry-run]` / `scenarios list\|check` | scenarios |
| `call OP JSON` | one raw control request |

Exit codes: 0 ok, 1 failed, 2 usage, 3 app not running, 4 refused by the app, 5 timeout, 130 interrupted.

Values: a set-like filter takes comma-separated codes (`set jobs.filter.fits strong_fit,partial_fit`; an empty
string clears it) and a number filter takes 0 for off. The order and the spaces do not matter; the control reads
back sorted.

## Scenarios

Built in (`cmd/vani-demo/scenarios/`, embedded in `vani-demo`): `quick-look`, `find-a-role`, `home-tour`,
`jobs-browse`, `insights`, `job-detail`, `tailored-resume`, `resume-studio`, `cover-letter`, `audit`,
`pipeline-run`, `answers`, `activity`, `browsers`, `settings`, `models`, `guided-setup`, `labs` (advanced tools
run on request, and the two settings off until turned on, scheduling and self-identification) and `highlights` (the
one to share).

A scenario is `{name, title, description, labs, window?, appearance?, steps: [{op, args, hold_ms?, note?}]}`.
The whole file is checked against the catalog before anything runs, a failing step stops the play, and its
recording is kept as `incomplete-NAME.mp4`. `play FILE.json` runs your own file.

Writing one:

- Start from a known state: `dismiss`, `show` the pane, `wait loaded`; in Jobs also set `jobs.view` and
  `jobs.sort` and act `jobs.clear_filters` (allowed with nothing set). A scenario has to work on a root that was
  played on before as well as on a new one.
- Hold a caption at least 1 s plus 0.06 s per character. The app holds at most 280 characters. A caption sits at the bottom, or at the top when it would cover the end of what the spotlight shows, so set the spotlight first.
- After anything that reads or runs (`act`, `select`, `set` on a filter), `wait idle` before the next shot.
- Say on screen when a feature is opt-in, and when a result is scripted.

## Adding a surface when a view is added

1. Give it an id in `cmd/vani-demo/catalog.json` (and its controls, actions, anchors) and in the Swift
   catalog, which a test pins to that file (`macos/Sources/VaniApplyKit/DemoCatalog.swift`).
2. Add the one-line seam at the view (`.demoSurface`, `.demoChoice`, `.demoAction`, `.demoAnchor`, ...;
   `macos/Sources/VaniApply/DemoSeam.swift`). A guardrail test fails for a new pane, sheet, popover, window
   or enum picker with no demo id.
3. Tag it `labs` only if the code shows it is opt-in or off by default.
4. Show it in a scenario; `scripts/demo.sh check` fails until one does. The tours pick it up by themselves.

## Recording

The app records itself: `record.start` / `record.stop` write a constant frame rate `.mp4` (h264 or hevc,
30 fps by default) under `<root>/out`, including its sheets, popovers and the captions. Two backends, neither
of which needs or asks for the screen recording permission:

- `screencapturekit` (macOS 14.4 and later): the window server's own picture of the app's windows. While it
  records, macOS puts a screen sharing symbol in place of the window's close, minimize and zoom buttons.
- `in-process` otherwise, or when the first cannot start: the app draws its own windows. It cannot draw Liquid
  Glass or live blur, menus, Metal or video layers, or the real pointer (`cursor` draws one).

You can go on working in other apps while it records. The demo app has no Dock icon and cannot come to the
front or take the keyboard; its window is on every Space and stage, one level below ordinary windows, and may be
covered. `scripts/demo.sh up --activate` makes it an ordinary app, until you turn to another one.

A take whose picture is blank, stands still because nothing arrives, or shows a window that is not in its
place for more than half a second is ended at once and leaves no file. `record.status` then has a `failure`
that says from which second on, the next step of a play fails with it, and so does `record.stop`. Do not
minimize or close the demo window, or let the display sleep by hand, during a take.

A finished take is judged before it gets its name. One that is blank, repeats more than 10% of its frames, or is
shorter than its scenario is kept as `incomplete-NAME.mp4`, the command fails and names that file, and an
earlier good `NAME.mp4` stays as it was. Above 2% the take is kept as a good one with a warning, on the terminal
and as `warning` in `--json`; close what loads the machine and record again. In the protocol this is
`record.stop` with `partial` (the play broke off) and `at_least_s` (how long a whole one is).

`vani-demo status` says which backend a running app has.

## Limits

- macOS only. One recording at a time, at most 15 minutes (`play` refuses a scenario over 14).
- Scripted answers are fixed text with short delays: they show the flow, not the quality of any model.
- Semantic matching, Jarvis, the Chrome or Safari extensions themselves, and external pages are not shown.
- `window` takes 640 to 5120 wide and 480 to 2880 tall in the app.
- A tour is generated and plain; the scenarios are the polished versions.

## Troubleshooting

| What you see | Do |
|---|---|
| exit 3, app not running | `scripts/demo.sh up`; `vani-demo status` for the root |
| `was only partly set up` | `scripts/demo.sh up --reset` (after `down`) |
| a play says frames were dropped | the machine was busy: record again, or lower what else runs |
| `running app does not have what ... needs` | the bundle is older than the checkout: `down`, `build --rebuild`, `up` |
| `not_available ... is not wired or not offered here` | the surface has nothing to show now (no job selected, a feature unavailable) |
| `this build of the demo app has no recorder` | the bundle was built without the recorder; `snap` and `record` need it |
| `timeout` on `wait idle` | something is still running; `status` shows the pane, try again or raise `--timeout-ms` |
| control socket path too long | a shorter `--root` |
| `go build failed` in a worktree | set `GOWORK` |
