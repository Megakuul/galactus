# Spike: live screen streaming with input (R9.3)

Written 2026-12-21 with `internal/screencast`. Everything under "Measured"
and "Verified by running" was run on one machine: NixOS, kernel 7.2, Ryzen 7
3800X (16 threads), Radeon RX 7800 XT (Mesa 26.2, radeonsi), niri as the
Wayland session; sway 1.12, ffmpeg 9.0.2, Chromium 157 from nixpkgs. The
machine was in use by about fifteen other build and test jobs the whole time
(load average 20 to 30 on 16 threads), so the latency figures are
pessimistic and vary by a factor of two between runs; CPU time is less
affected. Nothing was run on macOS, Windows, an NVIDIA or Intel GPU, a
phone, or through a real control plane and tunnel.

## What it is for

The owner builds desktop programs, compositors and games with agents and
wants to see them run on a node, and poke at them, from a phone or another
PC. Until now there were single screenshots.

Two things can be streamed, and they are treated differently:

| | The node's own session | A virtual display |
|---|---|---|
| What | The desktop of whoever sits at the machine | A headless compositor a job runs its GUI in |
| Who sees it otherwise | The person at the machine | Nobody |
| Viewing | Only with the owner's consent on the node (`Options.AllowSession`; the helper sets it from `--allow-screenshots`) | Always |
| Input | Only with a second consent on the node (`Options.AllowSessionInput`), whoever started the stream | Always |
| Unattended | Yes on wlroots compositors and X11; not on GNOME and KDE (portal dialog) | Yes |
| GPU | The session's | The render node, or software |

The virtual display is the better default for agent work: it does not need a
monitor, does not disturb the person using the machine, and shows nothing
that is not the job's.

## Design

No message of the node protocol was added. A stream is an HTTP handler; the
preview mechanism that exists carries it to the logged in owner on a preview
host name.

```
 job's GUI ──► sway (headless)            node helper                      control plane        browser
               wlr-screencopy  ──shm──►  screencast.Server                  preview proxy
               virtual pointer ◄───────   capture loop ─raw─► ffmpeg ─FLV─┐  (own host name,
               virtual keyboard           hub: one encoder, all viewers ◄─┘   owner's login)
                                          HTTP handler ◄── Server.Dial ◄── tunnel ◄──────────── viewer page
                                            /            viewer (HTML, JS, CSS, embedded)        WebCodecs
                                            /video       WebSocket, H.264 access units  ───────► canvas
                                            /video.mjpeg multipart JPEG (fallback)
                                            /input       WebSocket, JSON  ◄──────────────────── pointer, keys
                                            /still.png   one picture
                                            /status      JSON
```

- **`screencast.New(Options) (*Server, error)`**, `Handler()`, `Dial()`,
  `Still(ctx)`, `Status()`, `Close()`. `New` does not fail for what the
  machine lacks; the server then exists and `/status` and the page say what
  is missing.
- **`screencast.VirtualDisplay(ctx, DisplayOptions) (*Display, error)`**
  with `Env()`, `Environ(base)`, `Mounts()`, `Done()`, `Close()`.
- **`Server.Dial()`** gives the helper a connection to the handler without
  a listening socket. This matters twice: a tunnel to the node's own
  loopback needs `--allow-local-tunnels`, which a stream should not depend
  on; and a stream on a real localhost port could be opened, and given
  input, by every job that shares the node's network (all jobs on macOS and
  Windows). `Handler()` on a real listener works too and is what the tests
  use.
- The viewer is one page of three embedded files under the policy
  `default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'
  blob:; connect-src 'self'; base-uri 'none'; form-action 'none';
  frame-ancestors 'none'`. Nothing inline, nothing external. All paths are
  relative. Requests whose `Host` is not localhost are refused (DNS
  rebinding), and WebSocket handshakes whose `Origin` is not the `Host`.

### Video transport: H.264 over a WebSocket, decoded with WebCodecs

One binary WebSocket message per unit: a 20 byte header (kind, version,
sequence number, capture time in microseconds, width, height; layout in
`frame.go`) and a payload that WebCodecs takes as it is: the `avcC`
configuration record, or one access unit in AVCC form. A viewer starts at a
key frame; after a gap in the sequence numbers it waits for the next.

The encoder is one ffmpeg process per stream writing **FLV** to a pipe. FLV
was chosen by elimination: a raw H.264 stream only shows that a frame is
complete when the next one begins, and ffmpeg's fragmented MP4 holds each
frame until the next arrives. Either adds a frame of latency, and on a
screen that changes now and then the last change would never be shown. FLV
hands out every frame with its length the moment it is encoded, with the
`avcC` record and the size in front.

Sharing: the hub keeps the messages since the last key frame (at most two
seconds). A viewer that joins gets the configuration and that group and is
live at once; no key frame is forced and the other viewers notice nothing. A
viewer that cannot take the data as fast as it is produced has its queue
dropped and continues at the next key frame.

### Capture and input on Wayland: a client of our own

The helper may not use cgo, so `internal/screencast` speaks the Wayland wire
protocol itself (`wl_linux.go`, 300 lines) and implements three protocols:

- `wlr-screencopy` with shared memory buffers and `copy_with_damage`: the
  compositor answers a frame request only when the output has changed. A
  still screen costs nothing, without any polling.
- `wlr-virtual-pointer` (absolute positions on the streamed output, buttons,
  wheel notches) and `virtual-keyboard`.

Shelling out instead (grim per frame, wlrctl and wtype per event) was
measured and costs a process per frame and per key: see the table.

The keyboard uploads a keymap of its own (`keymap.go`). Keys sit where a US
keyboard has them, so that software reading scan codes (games) sees sensible
keys and held modifiers combine as usual (Ctrl+C is Ctrl and the C key). A
symbol a US keyboard does not have, or has on the other shift level than the
one the viewer is holding (`#` typed unshifted on a German keyboard, or text
from a phone's on-screen keyboard), gets one of 110 spare one-level keys;
the keymap is then sent again. The browser's `KeyboardEvent.key` decides
what is typed, so the viewer's own layout applies; `code` only pairs a
release with its press. Whatever a viewer still holds when it disconnects is
released.

### Resource discipline

- Nothing is captured or encoded without a viewer; capture and encoder stop
  three seconds (`Options.Linger`) after the last one left. Verified:
  no ffmpeg process before the first viewer and after the last.
- One encoder for all viewers of a codec.
- Capture is driven by damage: a still screen produces no frames, no
  encoder work and no traffic.
- Caps: 30 frames per second (`FPS`, at most 60), 1920x1080 (`MaxWidth`,
  `MaxHeight`; larger screens are scaled down, on the GPU with VAAPI),
  4 Mbit/s (`BitrateKbps`), x264 preset `ultrafast` (`Preset`), JPEG
  fallback at 10 frames per second (`MJPEGFPS`).
- The encoder is found by trying (`probeEncoder`): VAAPI on each render
  node, NVENC, then libx264; VideoToolbox on macOS; NVENC, AMF, QSV on
  Windows. If the hardware encoder fails on real input the stream falls back
  to libx264 once and says so in the status.
- ffmpeg and the display server are separate processes: the helper's own
  cgroup share is what the capture loop and the JPEG fallback use.

## Measured

`TestMeasure` (`GALACTUS_SCREENCAST_MEASURE=1`): a 1920x1080 sway headless
display composed with the GPU, the test client in it, the viewer page in
headless Chromium (software decoding) on the same machine.

- **Latency** is glass to glass minus the glass: the test client draws the
  current time into each frame as a row of black and white blocks; the page
  reads it back from the canvas right after painting the decoded frame and
  subtracts it from its clock. It contains the compositor's repaint (up to
  17 ms at 60 Hz), capture, encoding, the WebSocket on localhost, decoding
  and painting. It does not contain a network, the tunnel through the
  control plane, or a display's refresh.
- **Content**: "desktop" is a still, striped window with a 200 pixel box
  moving through it (the client repaints and damages its whole window every
  frame, so capture has the full cost and the encoder little to do); "full"
  is a scrolling pattern with detail in every pixel, the worst case, like a
  game in motion.
- **CPU** is CPU time in percent of one hardware thread, per process:
  the helper's part (capture loop, the test itself and for MJPEG the
  encoding), ffmpeg, and sway. sway composing the client without any viewer
  costs 12 to 13 %; the difference to that is what capturing costs it.

| Content | Stream | Latency median / p95 | fps | kbit/s | helper | ffmpeg | sway |
|---|---|---|---|---|---|---|---|
| desktop | no viewer | - | - | - | 0 % | - | 12 % |
| desktop | **H.264 h264_vaapi, 30 fps** | 84 / 116 ms | 28 | 306 | 16 % | 40 % | 25 % |
| desktop | H.264 libx264 ultrafast | 88 / 135 ms | 27 | 1 209 | 17 % | 83 % | 26 % |
| desktop | H.264 libx264 veryfast | 94 / 116 ms | 27 | 740 | 16 % | 110 % | 25 % |
| desktop | MJPEG built-in, 10 fps cap | 139 / 266 ms | 7 | 9 858 | 38 % | - | 15 % |
| desktop | MJPEG built-in, 30 fps cap | 114 / 166 ms | 12 | 16 292 | 61 % | - | 17 % |
| full | no viewer | - | - | - | 0 % | - | 13 % |
| full | **H.264 h264_vaapi, 30 fps** | 85 / 117 ms | 29 | 3 874 | 17 % | 46 % | 25 % |
| full | H.264 libx264 ultrafast | 75 / 89 ms | 30 | 4 007 | 18 % | 113 % | 26 % |
| full | H.264 libx264 veryfast | 107 / 151 ms | 26 | 3 494 | 16 % | 186 % | 23 % |
| full | MJPEG built-in, 10 fps cap | 96 / 117 ms | 8 | 14 244 | 44 % | - | 17 % |
| full | MJPEG built-in, 30 fps cap | 100 / 109 ms | 14 | 26 794 | 82 % | - | 19 % |

In a quieter minute the same H.264/VAAPI stream measured 46 ms median and
54 ms p95 (`TestViewerInChromium`); 80 to 100 ms is what it does on a
saturated machine. The test client does not render faster than about 30
frames per second at this size, so a 60 fps cap measured the same as 30 and
is left out. The MJPEG rows do not reach their cap because the built-in
encoder takes about 50 ms of CPU time per 1080p frame.

Encoder alone, 300 frames of ffmpeg's `testsrc2` at 1080p30 through a pipe
(`ffmpeg -re ... | ffmpeg -f rawvideo ...`), CPU seconds per 10 seconds:

| Encoder process | CPU | Note |
|---|---|---|
| reading the pipe, encoding nothing | 13 % | the floor of this design: 250 MB/s of pixels |
| h264_vaapi, pixels uploaded as BGR, converted on the GPU | 21 % | **what is used** (`format=bgr0,hwupload,scale_vaapi=format=nv12`) |
| h264_vaapi, converted to NV12 on the CPU first | 60 % | the usual recipe; kept as second candidate for drivers that refuse BGR |
| libx264 ultrafast, zerolatency | 99 % | the software fallback |
| libx264 superfast / veryfast | 115 % / 127 % | better picture per bit, not worth the CPU here |
| mjpeg (ffmpeg), q 5 | 72 % | 18.7 Mbit/s |

Other ways to capture the same display, 10 seconds each:

| Candidate | CPU | Bandwidth | Latency | Verdict |
|---|---|---|---|---|
| wf-recorder, h264_vaapi, GPU buffers (dmabuf), FLV to a pipe | **5 %** | 0.2 to 0.5 Mbit/s | **0.5 to 4 s**, erratic | Rejected for now: the cheapest by far, but it queues frames; it is a recorder. Was wired in, measured in the viewer, and taken out again. |
| wf-recorder, libx264 ultrafast | 83 % | 0.6 Mbit/s | same | No gain over ffmpeg. |
| wayvnc (30 Hz), ZRLE, measuring RFB client | 27 % | 21 Mbit/s (Raw: 73) | not measured | Rejected: 70 times the bandwidth of H.264 for the "desktop" content, through a tunnel that wraps data in JSON. Would also need an RFB client with ZRLE or Tight in the page. Its H.264 encoding would need WebCodecs in the page as well, so nothing is saved. |
| grim in a loop | 23 ms of CPU and 45 ms per capture | - | - | Rejected: at most 20 fps, a process per frame. |
| this package: screencopy in process | helper 16 %, sway +12 % at 30 fps | | see above | Used. |

## The choice

**Default: H.264, hardware encoded where it works, as access units over a
WebSocket, decoded with WebCodecs.** 0.3 Mbit/s for desktop content and at
most the cap for full motion; 50 to 100 ms; decodes in hardware on phones;
no buffer on the receiving side, because the page paints each frame when it
is decoded and there is no media element with a jitter buffer. It needs
WebCodecs (Chrome and Edge 94, Safari 16.4, desktop Firefox 130) and a secure
context, which a preview host on HTTPS is.

**Fallback: JPEG images over `multipart/x-mixed-replace`**, encoded in the
helper itself, read by the page with `fetch` and painted on the same canvas.
Works in every browser, on plain HTTP, and on a node without ffmpeg. It
costs 30 to 50 times the bandwidth and more CPU per frame, hence the cap of
10 frames per second. The page chooses it when the status says H.264 is not
available, when the browser has no `VideoDecoder`, when the decoder fails
before the first frame, or with `?mode=mjpeg`.

Not chosen:

- **fMP4 or WebM through Media Source Extensions.** Same encoder, but a
  media element buffers and plays on a timeline: several hundred
  milliseconds at best, and a damage driven stream has no steady timeline.
  ffmpeg's fMP4 muxer also holds back one frame. iPhones only have
  ManagedMediaSource since iOS 17.1.
- **WebRTC.** The best latency over a bad network, but it wants UDP and a
  path of its own; the preview is a TCP tunnel through the control plane.
  Over TCP it has no advantage over this.
- **VNC or RDP bridged to the page** (wayvnc, `weston --backend=vnc|rdp`).
  Input comes for free, but see the table for the bandwidth; and the input
  side turned out to be the small part (250 lines).

Software H.264 at full motion costs a whole core. On a node without a
usable hardware encoder the owner may prefer `FPS: 15` or a lower
`MaxHeight`; the options exist, no policy picks them yet.

## What each system supports

| System | Capture | Input | Consent, unattended use | State |
|---|---|---|---|---|
| Virtual display: sway headless | wlr-screencopy, in process | virtual pointer and keyboard, in process | None needed | **Verified** end to end in Chromium, GPU and software composed |
| Virtual display: Xvfb | ffmpeg `x11grab` | xdotool (XTEST) | None needed | **Verified**: stream start, still, pointer position. Keys through xdotool not verified. No GPU. |
| Linux session, wlroots compositors (sway, Hyprland, niri, river, labwc, wayfire, cage) | wlr-screencopy | virtual pointer and keyboard | No dialog: the compositor trusts its clients. The owner's two switches on the node are the only gate. | Capture **verified on niri** (status and one still of the real 2560x1440 session, discarded unseen) and on cage headless. Video and input on a real session not run. First output only. |
| Linux session, GNOME and KDE | Only xdg-desktop-portal ScreenCast with PipeWire | Only portal RemoteDesktop (libei) | A dialog a person must answer, per session (GNOME can remember); never unattended | **Not implemented.** The status says so. |
| Linux session, X11 | ffmpeg `x11grab` | xdotool | No dialog. X11 has no boundary between clients at all. | Same code as Xvfb; not run on a real X session. |
| Linux, no session (KMS) | ffmpeg `kmsgrab` | uinput | Needs CAP_SYS_ADMIN | Not implemented, and not wanted: the helper has no such rights. |
| macOS | ffmpeg `avfoundation` ("Capture screen 0") | Not implemented | macOS asks once for Screen Recording permission for the helper; a person must grant it in System Settings | **Untested**, marked `untested` in the status |
| Windows | ffmpeg `gdigrab` (`ddagrab` would be cheaper with a GPU) | Not implemented | None, but the helper must run in the interactive session, not as a service | **Untested**, marked `untested` in the status |

H.264 encoders tried in this order, first that encodes three test frames
wins: Linux `h264_vaapi` (verified, AMD), `h264_nvenc` (untested), `libx264`
(verified); macOS `h264_videotoolbox`, `libx264` (untested); Windows
`h264_nvenc`, `h264_amf`, `h264_qsv`, `libx264` (untested).

### Virtual display: which compositor

| | Result |
|---|---|
| **sway, `WLR_BACKENDS=headless`** | Chosen. Resolution and scale by configuration, several windows, xdg-shell and layer-shell, Xwayland for X11 programs, screencopy and virtual input. Up in under half a second. With `WLR_RENDERER=gles2` and `WLR_RENDER_DRM_DEVICE=/dev/dri/renderD128` it composes on the GPU; verified in the display: `glmark2-es2-wayland` reports the RX 7800 XT (5 398 fps in its shading scene), `glxinfo` through Xwayland reports direct rendering on it. With `WLR_RENDERER=pixman` it composes in software (verified); tried automatically when the GPU start fails. wlroots logs "Failed to get backend DRM FD" once on the headless backend; no effect was found. |
| cage, headless | Works with the same capture and input code (verified: status, still). No way to set the resolution (1280x720) and one maximised program only; kept out. |
| `weston --backend=headless` | Starts, but offers neither wlr-screencopy nor the virtual input protocols; its own ways are a screenshooter for debugging and the VNC, RDP and PipeWire backends. Not used. |
| Xvfb | For nodes without sway. Software only. |

A compositor under test runs nested in the sway display through its Wayland
backend like any other client.

## Consent rules as implemented

1. `New(Options{})` streams nothing. Either `Display` is set, or
   `AllowSession` is.
2. `AllowSession` (viewing the node's own session) and `AllowSessionInput`
   (pointer and keyboard in it) are separate, both off by default, and are
   meant to be set by the helper from the owner's stored local decisions:
   never from the control plane, a request, or a job.
3. `StartedBy` (owner or job) is shown in the status and the refusal text.
   It never widens anything: a stream a job asked for gets input to the real
   session exactly when the owner's switch is on, like any other.
4. Without input consent the server does not connect a virtual pointer or
   keyboard to the session at all; it only lists the compositor's
   protocols. `/input` answers 403 with the reason, the page shows "view
   only".
5. A virtual display always takes input: it contains only what the job
   drew.
6. Nothing in this package opens a portal dialog or touches the real
   session unless rule 1 allows it. During this spike the real session was
   touched once, deliberately: one silent screencopy frame to verify niri,
   see the table.

## Nix packages for the helper's PATH

| Backend | Packages | Without them |
|---|---|---|
| Virtual display (default) | `sway` | `VirtualDisplay` returns "sway is not installed" (or uses Xvfb) |
| X11 programs in the virtual display | `xwayland` | The display has no `DISPLAY` |
| H.264, any backend | `ffmpeg` (has VAAPI and libx264; 1 GiB closure) | JPEG stream and stills only, made in the helper; status gives the reason |
| Capturing X11: Xvfb displays and real X sessions | `ffmpeg-full` instead of `ffmpeg`: nixpkgs builds plain `ffmpeg` without xcb, so it has no `x11grab` (1.5 GiB closure) | Status: "built without the x11grab input device" |
| Xvfb virtual display | `xorg-server` (the attribute that has `Xvfb`) | "Xvfb is not installed" |
| Input on X11 | `xdotool` | View only, status gives the reason |
| Hardware encoding | The system's VAAPI driver (`hardware.graphics.enable`), access to `/dev/dri/renderD*` | libx264 |
| Capture and input on wlroots sessions and sway displays | nothing | |

Tests: `nix shell nixpkgs#sway nixpkgs#xwayland nixpkgs#ffmpeg-full
nixpkgs#xorg-server nixpkgs#xdotool nixpkgs#chromium -c nix develop -c go
test -race ./internal/screencast/...`. Without the tools the tests that need
them skip.

## Verified by running

- `go test -race ./internal/screencast/...` in the shell above, and with
  plain `ffmpeg` (the Xvfb stream test then skips); `go vet`; `gofmt`;
  `CGO_ENABLED=0` builds, vet and test compilation for darwin and windows,
  amd64 and arm64.
- `TestViewerInChromium`: display, animated client, stream, the page in
  headless Chromium, in both modes: frames arrive and their time code
  advances; no Content-Security-Policy violation, console error or
  exception; a mouse click in the browser reaches the client at the display
  coordinates that correspond to the place clicked; a key arrives as that
  key (`a` on its US key, `ä` on a spare key); the encoder is gone after the
  page is left.
- `TestSharedEncoder`: configuration, then key frame, for a viewer that
  joins mid stream; one ffmpeg for two viewers; none without viewers.
- `TestMJPEGAndStill`: software composed display, no ffmpeg on the PATH.
- `TestSessionInputNeedsConsent`, `TestSessionNeedsConsentToView`.
- `TestVirtualDisplayLifecycle` (sway and Xvfb): environment, Xwayland
  reachable, ends with its context, no process and no directory left.
  `TestDisplayDiesWithHelper`: the display ends when the process that made
  it is killed.
- `TestMissingTools`, `TestXvfbStream`, `TestSizeCap` (scaling on CPU and
  GPU), `TestDial`, and unit tests of the framing, the FLV and JPEG readers,
  the keymap, the conversions and the handler's headers.

## Not verified, and open

- **A phone.** The touch handling (tap, long press, drag, two finger scroll,
  pinch) and the on-screen keyboard field were written against the
  specifications and never touched by a finger. Expect to adjust them.
  Hardware decoding on iOS and Android was not seen.
- **The real path**: tunnel, preview proxy, TLS. The handler was only
  reached on localhost and through `Dial` in process. The tunnel carries
  data as JSON, which costs the control plane CPU in proportion to the
  bitrate; at 4 Mbit/s per viewer that should be looked at.
- **macOS, Windows, NVIDIA, Intel**: written, not run. Input on macOS and
  Windows is not implemented.
- **GNOME and KDE sessions**: need the portal; not implemented. A virtual
  display works on those machines regardless.
- **Zero copy capture.** wf-recorder shows what is possible: 5 % of a core
  instead of 55 % (helper plus ffmpeg), by handing the compositor's GPU
  buffers to the encoder. ffmpeg's command line cannot take a dmabuf, and
  doing it in process needs libva, which is cgo. Options: a small C helper
  program in the Nix package; a patch to wf-recorder for unbuffered output;
  or waiting for a pipewire/dmabuf input in ffmpeg. Until then the cost of a
  stream at full motion is about half a core with VAAPI and more than one
  with libx264; with a still screen it is nothing.
- **Bitrate does not adapt** to a slow viewer; frames are dropped until the
  next key frame instead. All viewers share one quality.
- **Several outputs**: the first one is streamed.
- **Clipboard, audio, touch events as touch** (they arrive as pointer
  events), key repeat for spare keys, IME composition: not done.
- **The virtual X display is open to other local users**: Xwayland and Xvfb
  are started without an authority file, and their sockets live in
  `/tmp/.X11-unix`. The Wayland socket is in a directory only the helper's
  user can enter. On a node shared with people one does not trust, use
  `NoXwayland`.
- The display's directory in `$XDG_RUNTIME_DIR` is left behind when the
  helper is killed (the display server itself is not).

## Integration (not done here: other packages)

The package imports nothing of Galactus, and by the rule that packages under
`internal/` do not import each other, only `cmd/galactus-node` imports it.
`internal/node/agent` and `internal/node/runner` each get one hook in their
`Config`, in the style of the `VirtualScreenshot` seam that is already
there. What the owners of the helper, the agent API and the UI need:

**Node helper, the tunnel** (`internal/node/agent/tunnel.go`, in
`tunnelOpen` in place of the `Runner.Dial` call). A stream has no port; the
helper answers the tunnel itself. New field `agent.Config.ScreenDial
func(jobID string, port int) (c io.ReadWriteCloser, handled bool, err
error)`:

```go
var c io.ReadWriteCloser
var err error
handled := false
if s.a.cfg.ScreenDial != nil {
	c, handled, err = s.a.cfg.ScreenDial(open.JobID, open.Port)
}
if !handled {
	c, err = s.a.cfg.Runner.Dial(dctx, open.JobID, open.Port)
}
```

**Node helper, the streams** (`cmd/galactus-node`): a map from job ID to
`*screencast.Server`, plus one lazily made server for the node's session.

```go
// The node's own session: made on first use, only with the owner's consent.
func (s *screens) session() (*screencast.Server, error) {
	c := owner.get()
	if !c.AllowScreenshots {
		return nil, errors.New(agent.ScreenshotsOff)
	}
	if s.own == nil {
		s.own, _ = screencast.New(screencast.Options{
			AllowSession:      true,
			AllowSessionInput: c.AllowScreenInput, // new stored switch, --allow-screen-input
		})
	}
	return s.own, nil
}
// When the owner changes either switch: s.own.Close(); s.own = nil.

ScreenDial: func(jobID string, port int) (io.ReadWriteCloser, bool, error) {
	if port != screencast.TunnelPort {
		return nil, false, nil // an ordinary preview
	}
	srv, err := screens.lookup(jobID) // "" = session()
	if err != nil || srv == nil {
		return nil, true, cmp.Or(err, errors.New("this job has no display"))
	}
	c, err := srv.Dial()
	return c, true, err
},
VirtualScreenshot: func(ctx context.Context, requestID string) ([]byte, bool, error) {
	srv := screens.forRequest(requestID) // however a request names a job
	if srv == nil {
		return nil, false, nil
	}
	png, err := srv.Still(ctx)
	return png, true, err
},
```

**Node helper, `galactus run --display`** (`internal/node/runner`, where
`displayAccess` is used today). `proto.JobSpec.Display` already exists and
today means the real session, gated by `--allow-display`. Suggested: it
means a virtual display unless the owner allowed the real one and the job
asks for that explicitly; that needs no new field for the common case. New
field `runner.Config.VirtualDisplay func(ctx context.Context, jobID string)
(env, mounts []string, done func(), err error)`, set in `cmd/galactus-node`:

```go
VirtualDisplay: func(ctx context.Context, jobID string) ([]string, []string, func(), error) {
	d, err := screencast.VirtualDisplay(ctx, screencast.DisplayOptions{Width: 1920, Height: 1080})
	if err != nil {
		return nil, nil, nil, err // "sway is not installed on this node", ...
	}
	srv, _ := screencast.New(screencast.Options{Display: d, StartedBy: screencast.OriginJob})
	screens.put(jobID, srv)
	return d.Env(), d.Mounts(), func() { screens.remove(jobID); srv.Close(); d.Close() }, nil
},
```

and in the runner, where the job's environment is put together:

```go
env, mounts, done, err := r.cfg.VirtualDisplay(jobCtx, jobID)
if err != nil {
	return failed("no display for this job: %v", err)
}
defer done()
// container job: bind each mount at its own path (m + ":" + m) and add the
//   variables; with --device /dev/dri (as for spec.GPU) the job renders on the GPU.
// native job: drop WAYLAND_DISPLAY and DISPLAY from the inherited
//   environment before adding env, or X11 programs land on the real screen
//   (what Display.Environ does).
```

**Agent CLI, `galactus screen [--node N | --job J]`** (`internal/agentapi`):
create a preview and print its URL, exactly as `galactus preview --port`
does, with the port fixed:

```go
p, err := previews.Create(ctx, core.Preview{
	NodeID: nodeID, JobID: jobID, // JobID "" = the node's own session
	Port: 1, // screencast.TunnelPort; agentapi may not import screencast
	SessionID: sessionID, ProjectID: projectID,
})
```

The rule that exists for screenshots (a session may only look at a machine
it ran a job on) belongs here too. `galactus screenshot --job J` is the
existing screenshot request, answered through `VirtualScreenshot`.

**Web UI**: nothing new. A stream is a preview; link to
`/api/v1/previews/{id}/open` with `target="_blank" rel="noopener"`. The page
brings its own controls and works on a phone. For a thumbnail, the UI cannot
fetch `/still.png` across origins; use the screenshot API.

**Nix module**: put the packages of the table above on the helper's PATH;
`sway`, `xwayland` and `ffmpeg` cover the default.
