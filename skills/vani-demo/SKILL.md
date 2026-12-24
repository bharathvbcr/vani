---
name: "vani-demo"
description: "Drive the Vani Apply demo app and record videos or screenshots of it from the command line, on invented data only. Uses `scripts/demo.sh` and `vani-demo` (catalog, show, set, act, caption, spotlight, snap, record, scenarios, tours) against a separate demo app and a throwaway root, never the owner's app, data or keys. Use when asked to demo Vani, record a feature, make screenshots of a pane or sheet, check that a screen can be reached, or write a demo scenario."
---

# Demo Vani

Read `docs/DEMO.md` for the reference. Every command takes `--json`.

- **Only the demo app.** Never launch, script or stop `/Applications/Vani Apply.app`, or read its data.
- **Do not take focus.** Do not pass `--activate` unless the owner asks.
- **One demo app at a time**, and never click its Copy buttons: the clipboard is the owner's.
- **Quit what you started**: `scripts/demo.sh down` when done.

## Record something

```sh
scripts/demo.sh up
scripts/demo.sh scenarios list
scripts/demo.sh record tailored-resume      # <root>/out/tailored-resume.mp4
scripts/demo.sh down
```

Check the exit code: 0 is a whole recording; 3 the app is not running; 4 the app refused a step; 5 timeout.
A file named `incomplete-...` is not a demo (a step failed, or it is blank, short or lost over 10% of its frames);
fix that and record again. On a `warning` about dropped frames (over 2%) look closely, or record again. Look at a frame or a `snap`
before you say a video is good: a play that succeeded has not been seen.

## Reach a screen

```sh
scripts/demo.sh catalog                              # ids of surfaces, controls, actions, anchors
scripts/demo.sh show jobs.detail --job 1
scripts/demo.sh act resume.build
scripts/demo.sh wait surface jobs.resume.confirm
scripts/demo.sh snap resume-cost
scripts/demo.sh dismiss
```

## Write a scenario

Copy one in `cmd/vani-demo/scenarios/`, then `scripts/demo.sh scenarios check FILE` and
`scripts/demo.sh play FILE`. Reset the state first, `wait idle` after each change, hold captions 1 s plus
0.06 s a character, say when a feature is opt-in and when a result is scripted, and describe only what the
app's views actually do. A built-in one must keep `scripts/demo.sh check` passing.
