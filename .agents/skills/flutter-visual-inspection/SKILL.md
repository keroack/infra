---
name: flutter-visual-inspection
description: Looks at the running Flutter app instead of guessing from logs. Screenshots the live UI, screenshots one widget, maps rendered widgets to source lines, flips theme and debug overlays at runtime, and closes the edit / hot reload / look loop over plain HTTP. Use when a change is visual, a layout overflows, a widget renders wrong, or a fix needs confirming in pixels.
---

# Flutter visual inspection

## Contents

- [When to use this](#when-to-use-this)
- [Core concepts](#core-concepts)
  - [Two lanes](#two-lanes)
  - [How the live lane works](#how-the-live-lane-works)
  - [An app can run several views](#an-app-can-run-several-views)
- [Workflows](#workflows)
  - [Workflow: see the change you just made](#workflow-see-the-change-you-just-made)
  - [Workflow: diagnose a layout overflow](#workflow-diagnose-a-layout-overflow)
  - [Workflow: inspect a state you cannot reach by hand](#workflow-inspect-a-state-you-cannot-reach-by-hand)
  - [Workflow: headless probe with no display](#workflow-headless-probe-with-no-display)
- [Reference](#reference)
  - [Driver actions](#driver-actions)
  - [Useful service extensions](#useful-service-extensions)
  - [Raw HTTP, without the driver](#raw-http-without-the-driver)
- [Verified limits](#verified-limits)
- [Troubleshooting](#troubleshooting)

## When to use this

Use it when the question is visual and the answer is a picture: after changing a
widget, theme, layout, or localized string; when the log reports a `RenderFlex`
overflow; when a fix needs confirming rather than asserting; when a reviewer
would ask "what does it actually look like now?".

It needs a Flutter app you can run in debug mode. A pure Dart project has no
widget tree to inspect, so this skill applies only once such a project is
intentionally converted to Flutter.

Do not use it for logic that a `flutter test` case can settle. A screenshot is
diagnosis, not an oracle. Promote a finding to a real test once you know what
the contract is.

## Core concepts

### Two lanes

| Lane | Needs a display | Shows | Use when |
| --- | --- | --- | --- |
| **Live** | yes | The real app, real adapters, real data, hot reload | Default. You are iterating on a change. |
| **Headless** | no | One widget you construct, at a size and clock you pin | No `DISPLAY`, CI, SSH, or you need a deterministic frame |

Prefer the live lane. It shows the app as the user gets it, including real
provider data and every window the app opens. Fall back to the headless lane
only when
there is no display, or when you need to pin inputs the live app will not hold
still.

### How the live lane works

`flutter run` in debug mode exposes a **Dart VM Service**, and that service
answers JSON-RPC **over plain HTTP GET**. So every capability here is reachable
with `curl` and `jq` — no WebSocket client, no debugger, no editor, and no
screen-capture tool. This driver is the inspection path; do not also MCP-reload
unless that is the running session. Any harness that can run bash can drive it.

Two mechanisms carry the whole loop:

- **Hot reload / restart** — `flutter run --pid-file P` accepts `SIGUSR1` for a
  hot reload and `SIGUSR2` for a hot restart. Reload keeps app state and
  re-runs `build`; restart re-runs `main` and discards state.
- **Screenshots** — `ext.flutter.inspector.screenshot` renders a widget subtree
  through `layer.toImage` on the Dart side and returns a base64 PNG. It is not
  a screen grab: it never captures window chrome, other windows, or the cursor.

The driver script wraps both, plus the tree and log parsing that is easy to get
wrong by hand:

```bash
.agents/skills/flutter-visual-inspection/scripts/flutter-visual.sh <action>
```

Requires `flutter`, `curl`, and `jq`. State lives in `build/flutter-visual/`,
which is already git-ignored.

### An app can run several views

An app that spawns extra windows re-enters the same entrypoint for each one, so
a running instance can hold **more than one Flutter view and isolate**. `views`
lists them; every other action takes `--view N`.

- View `0` is the window `main` opened first.
- Every further view is a separate window — a tray meter, a floating panel, a
  context menu — present only while the app keeps it open.

Screenshotting view `0` and concluding the other windows look fine is a mistake:
each is a different view with its own isolate and its own layout constraints.

## Workflows

### Workflow: see the change you just made

The core loop. Copy the checklist.

- [ ] 1. Start the app, once per session.
- [ ] 2. Edit the source.
- [ ] 3. Hot reload.
- [ ] 4. Screenshot and look at it.
- [ ] 5. Repeat from 2; stop when done.

**1. Start**

```bash
S=.agents/skills/flutter-visual-inspection/scripts/flutter-visual.sh
"$S" start
```

Leave it running for the whole session; a cold Linux build takes minutes, a
reload takes under a second. `"$S" status` reports whether one is already up.

**2. Edit** the widget as usual. If you changed an ARB file, regenerate first,
because reload only picks up Dart:

```bash
flutter gen-l10n
```

**3. Reload**

```bash
"$S" reload
```

It waits for the tool's own confirmation and prints it — `Reloaded 1 of 1630
libraries in 874ms`. `Reloaded 0 libraries` means nothing recompiled, so your
edit did not land where you thought. If a compile error is reported, fix it and
reload again; the old code keeps running until a reload succeeds.

Reload preserves state. Use `"$S" restart` when the change is in `main`, a
provider's construction, or anything that only runs at startup.

**4. Look**

```bash
"$S" shot --out build/flutter-visual/after.png
```

Then actually open the PNG. Narrow it to the component you touched, which is
faster to read and far less ambiguous:

```bash
"$S" shot --widget 'SummaryCard' --scale 2.0 --out build/flutter-visual/card.png
"$S" tree --filter 'Summary'   # if you need the exact widget description
```

### Workflow: diagnose a layout overflow

An overflow prints a yellow-and-black banner in the app and a `RenderFlex
overflowed by N pixels` line in the log. Get all three signals:

**1. The message and the source line**

```bash
"$S" logs --errors
```

The framework names the offending widget's creation site, for example
`home_page.dart:212:16`. That is the `Column`, not necessarily the fix.

**2. The picture, with layout guides on**

```bash
"$S" shot --view 0 --debug-paint --scale 3.0 --out build/flutter-visual/overflow.png
```

`--debug-paint` draws the overflow banners and layout guides into the capture,
so you can see which child is too tall and by how much.

**3. The constraints**

```bash
"$S" render-tree --view 0 | grep -B5 -A15 'OVERFLOWING'
```

The render tree gives the actual `constraints:` and `size:` on each node. An
overflow is always a mismatch between an incoming `BoxConstraints` and a
child's natural size, and this is where you read both numbers.

Fix, `"$S" reload`, and re-shoot to confirm the banner is gone.

### Workflow: inspect a state you cannot reach by hand

Service extensions change the running app without an edit or a reload, which is
the fastest way to check a state that is awkward to reproduce.

```bash
"$S" toggle brightnessOverride Brightness.dark     # dark theme
"$S" shot --out build/flutter-visual/dark.png
"$S" toggle brightnessOverride Brightness.light    # put it back
```

Always restore what you flipped — these persist until the next hot restart.

Other useful ones: `debugPaint true` for permanent layout guides,
`repaintRainbow true` to see what repaints, `timeDilation 10.0` to slow
animations, `platformOverride iOS` to check platform-adaptive widgets.

### Workflow: headless probe with no display

Use `templates/headless_probe_test.dart` when there is no display, or when you
need a widget pinned to an exact size, locale, theme, and clock.

Run it **without copying it into `test/`**, so the suite and its risk profile
stay untouched:

```bash
cp .agents/skills/flutter-visual-inspection/templates/headless_probe_test.dart /tmp/probe_test.dart
# edit /tmp/probe_test.dart: import the widget, set constraints, build it
PROBE_OUT=/tmp/probe.png flutter test --no-pub /tmp/probe_test.dart
```

Three things the template already handles, each of which silently ruins a probe:

- **`tester.runAsync`** — `toImage` completes on a real engine callback. Called
  directly, it never resolves under the test binding's fake async and the test
  hangs until it times out.
- **`tester.takeException()`** — a probe that deliberately reproduces an
  overflow fails on the layout exception before it can write the image.
- **Font loading** — the test binding's default font has no glyphs, so every
  string renders as placeholder boxes. Geometry is still trustworthy; text is
  not, until a real font is loaded.

Delete the probe when the diagnosis is done. Promote it to a golden under
`test/` only if the visual contract is stable and worth reviewing on every
change.

## Reference

### Driver actions

| Action | Purpose |
| --- | --- |
| `start [--device ID] [--target FILE]` | Launch debug build, wait for the VM Service |
| `stop` / `status` | Terminate; report pid, URI, view count |
| `reload` / `restart` | `SIGUSR1` / `SIGUSR2`, waiting for confirmation |
| `shot [--view N] [--widget PATTERN] [--width N] [--height N] [--scale N] [--debug-paint] [--out PATH]` | Write a PNG |
| `views` | List Flutter views and isolates |
| `tree [--view N] [--filter REGEX]` | Project widgets with source file and line |
| `render-tree [--view N]` | Render tree with constraints and sizes |
| `toggle NAME [VALUE]` | Read or set an `ext.flutter.*` extension |
| `logs [--lines N] [--errors]` | Recent output, or only framework exceptions |

`--width` and `--height` are a bounding box; the capture keeps the widget's
aspect ratio, so asking for `420x140` on a wide thin banner returns `420x34`.
`--scale` is the maximum device pixel ratio — raise it to read small text.

### Useful service extensions

| Extension | Effect |
| --- | --- |
| `ext.flutter.inspector.screenshot` | Base64 PNG of a widget subtree |
| `ext.flutter.inspector.getRootWidgetSummaryTree` | Project widgets with `creationLocation` |
| `ext.flutter.debugDumpRenderTree` | Sizes, constraints, creator chains |
| `ext.flutter.debugDumpApp` / `debugDumpLayerTree` | Widget and layer trees |
| `ext.flutter.debugPaint` | Layout guides and overflow banners |
| `ext.flutter.brightnessOverride` | Force `Brightness.light` / `Brightness.dark` |
| `ext.flutter.repaintRainbow` | Colour-cycle repainting layers |
| `ext.flutter.timeDilation` | Slow animations down |
| `ext.flutter.platformOverride` | Force `android`, `iOS`, `linux`, … |

### Raw HTTP, without the driver

Every action is a plain GET, if a harness needs to call it directly:

```bash
URI=$(grep -a 'Dart VM Service' build/flutter-visual/run.log \
  | grep -oE 'http://127\.0\.0\.1:[0-9]+/[A-Za-z0-9_=-]+/' | tail -1)
ISO=$(curl -s "${URI}_flutter.listViews" | jq -r '.result.views[0].isolate.id')
RID=$(curl -s --get --data-urlencode "isolateId=$ISO" --data-urlencode "objectGroup=g" \
  "${URI}ext.flutter.inspector.getRootWidget" | jq -r '.result.result.valueId')
curl -s --get --data-urlencode "isolateId=$ISO" --data-urlencode "id=$RID" \
  --data-urlencode "width=1280" --data-urlencode "height=720" \
  "${URI}ext.flutter.inspector.screenshot" | jq -r '.result.result' | base64 -d > shot.png
```

The log advertises a DevTools URL on the same host and port; match the
`Dart VM Service` line or you will extract the wrong one. `valueId` is issued
per inspector object group, so fetch it fresh rather than reusing a literal.

## Verified limits

Checked against Flutter 3.47 (Dart 3.13) on Linux:

- **Debug builds only.** The inspector extensions depend on widget-creation
  tracking, which profile and release builds do not carry.
- **Impeller blocks the engine-level screenshots.** `_flutter.screenshotSkp`
  returns *"Cannot capture SKP screenshot with Impeller enabled"* and
  `_flutter.screenshot` returns *"Could not capture image screenshot"* on the
  Linux Impeller backend. `ext.flutter.inspector.screenshot` renders Dart-side
  and works — use it, and ignore advice that points at the other two.
- **Signals are POSIX.** `reload` and `restart` do not work from Windows Git
  Bash. On Windows, run `flutter run` in an interactive terminal and press `r`
  / `R`; the read-only actions (`shot`, `tree`, `render-tree`, `toggle`,
  `views`) still work, because they are only HTTP.
- **A screenshot is not a screen grab.** It renders the widget tree, so it
  excludes window decorations, overlapping windows, and the pointer, and it
  does not prove the window is actually on screen or correctly positioned.
- **Toggles outlive the command.** `brightnessOverride`, `debugPaint`, and
  friends persist until you reset them or hot restart.

## Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| `jq: parse error` from any action | The URI was matched from the DevTools line. Re-check the `Dart VM Service` grep. |
| `no Flutter view at index N` | That window is not open. Run `views`. |
| `the inspector returned no image` | The matched widget paints nothing, or is not mounted. Pick another with `tree`. |
| `no widget matched /X/` | The description differs from the class name; keyed widgets read like `SummaryCard-[<'summary-daily'>]`. Run `tree` and match on the real text. |
| Reload says `Reloaded 0 libraries` | Nothing recompiled. The edit is not in a file the app imports, or it is an ARB file needing `flutter gen-l10n`. |
| Reload reports an error and the UI is stale | The old code is still running. Fix the compile error and reload again. |
| Change is in `main` and reload does nothing | Use `restart`. |
| Headless probe hangs until timeout | `toImage` outside `tester.runAsync`. |
| Headless probe fails with a layout exception | Consume it with `tester.takeException()`. |
| Headless text renders as boxes | No real font loaded; see `loadProbeFonts` in the template. |
