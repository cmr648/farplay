# Farplay: notes for Claude

Remote play for the owner's own Switch 2 on an AYN Thor (dual-screen Android handheld), on home Wi-Fi or over the internet. Goals, in order: lowest possible lag, efficiency, simple for the owner to use. Don't expect the owner to build anything by hand.

## Setup it targets
- Windows PC, Ryzen 7 (GPU not confirmed), generic "4K HDMI" USB capture card.
- ESP32-S3 running **Pokémon Automation's PABotBase2 firmware**. It must keep working without reflashing. COM/UART port to the PC, USB/OTG port to the Switch 2 dock.
- Tailscale for access; `tailscale serve --bg 8787` gives the https address that the Thor's browser needs for controllers and for installing the app.

## Layout
- `main.go` HTTP, login, settings. `config.go` farplay.json. `update.go` self-update from GitHub releases, with rollback.
- `media.go` runs ffmpeg (dshow in, H.264 as FLV and Opus as Ogg out) only while someone plays.
- `rtc.go` `dtls.go` `srtp.go` `sctp.go` hand-written WebRTC server: ICE-lite, one UDP port (8788), no dependencies.
- `input.go` merges input from both screens. `serial.go` finds the board. `pabb.go` speaks PABotBase2. `os_*.go` platform code.
- `web/` the Thor client: `/` play, `/deck` bottom screen, `/setup` PC setup. Plain JS, no build step. CSP blocks inline styles and scripts.
- `firmware/` optional own firmware, for boards without Pokémon Automation.
- `e2e/` end-to-end tests; see `e2e/run.sh`.

## Rules
- **Every push to `main` that touches a non-.md file publishes a release that the owner's PC installs.** Test first, and ask before pushing. Put `[skip ci]` in the commit message for changes that shouldn't ship.
- The repo is public: never commit farplay.json, login codes, Tailscale names or addresses.
- Standard library only in Go. Versions are `0.3.<run number>`, set by the workflow.
- Keep these safety behaviours: controls release when a connection drops, the COM port is freed when idle, no updating while someone plays.
- FLV is deliberate: frames carry their length, so each is sent without waiting for the next. So are zero playout delay, separate audio/video streams and no RTCP sender reports (they avoid lip-sync delay).
- PABotBase2 live input is CQ_REPLACE_ON_NEXT plus a 400 ms state, refreshed every 100 ms. Protocol version checked: 20260618xx.

## Status (1 January 2027)
Verified in simulation on Linux only. **Not yet confirmed on real hardware:** capture card, AMD encoding, ESP32 on a Switch 2, controls and dual screens on the Thor, and the Windows self-update (0.3.1 to 0.3.2 was to be the first try). Ask the owner how these went before building on them.

## Ideas discussed
- Native Android app driving both screens from one icon, possibly with less lag.
- Gyro and rumble, through Pokémon Automation's Pro Controller mode.
- Automatic quality changes on weak connections (today it's manual presets).
- Forcing keyframes on demand; ffmpeg's command line can't, so there is one every second.
