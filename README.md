# Farplay

Play your own Switch 2 from an AYN Thor.

    Switch 2 dock --HDMI--> capture card --USB 3--> PC --UDP video--> Thor
    Switch 2 dock <--USB--- ESP32-S3 <----serial--- PC <--UDP input-- Thor

## 1. The ESP32-S3
**Already using Pokémon Automation? Don't reflash.** Farplay works with their PABotBase2 firmware (protocol 2026061800, the version current on 1 January 2027).

- On the Switch, turn on **Pro Controller Wired Communication** in the controller settings.
- Wiring is the same: **COM/UART** port to the PC, **USB/OTG** port to the Switch 2 dock.
- Farplay keeps the controller type you last picked if it's a Pro Controller or wired controller. Otherwise it picks "NS1: Wired Pro Controller".
- Only one program can use the board at a time. Farplay lets go about 5 seconds after you stop playing, or a minute after the setup page checks it. In Pokémon Automation, disconnect the controller or close the program before you play.

**Board with nothing on it?** You can flash Pokémon Automation's firmware, or Farplay's own:

1. Install the Arduino IDE. In Boards Manager, install **esp32 by Espressif Systems**.
2. Open `firmware/farplay_pad/farplay_pad.ino`.
3. Under Tools, choose Board **ESP32S3 Dev Module**, USB Mode **USB-OTG (TinyUSB)**, USB CDC On Boot **Disabled**, Upload Mode **UART0 / Hardware CDC**.
4. Connect the COM/UART port to the PC, pick that COM port, and click Upload.

## 2. Set up the PC
1. In PowerShell: `winget install Gyan.FFmpeg`
2. Plug the capture card into a **USB 3** port. Close OBS, Pokémon Automation and the Arduino IDE, because only one program can use the card or COM port at a time.
3. Run `farplay.exe`. If Windows Firewall asks, allow it. The exe isn't signed, so SmartScreen may warn you; you can build it yourself instead (below).
4. The setup page opens. Check that Controller says "Ready". After a minute it goes back to "Idle", which is normal: it connects again when you press Play. If the card, sound or port is wrong, choose it there.

The controller shows up on the Switch after the first button press. Wake the Switch before you leave, and turn off its auto-sleep: this kind of wired controller isn't expected to wake it.

## 3. Away from home
Don't forward ports on your router. Use Tailscale, which makes a private encrypted link between your devices.

1. Install Tailscale on the PC and the Thor, and sign in to the same account on both.
2. On the PC, run once: `tailscale serve --bg 8787`
3. On the Thor, open the `https://...ts.net` address it prints, in Chrome.
4. Log in with the code from the Farplay window. In Chrome's menu choose **Add to Home screen**, then **Install**. The Farplay icon then opens full screen and goes straight into the game.

Use the https address: browsers can block controllers and keep-awake on plain http.

## 4. The bottom screen
Open the same address with `/deck` on the end on the bottom screen. You can install it the same way; it gets its own "Farplay Deck" icon. It has Home, Capture, picture quality and live lag numbers. If Chrome won't run on both screens at once, use a second browser for the deck. Your physical buttons are sent from whichever screen has focus.

## Updates
- **PC:** when a new version is out, an Update button appears on the setup page and on the Thor before you press Play. Farplay downloads it, checks it, swaps itself and restarts in a few seconds. Tick "Install updates automatically" on the setup page to skip the button.
- **Thor:** nothing to update. The PC serves the page, so it reloads by itself when the PC changes version.
- Your login, settings and button profiles are kept. There is only ever one `farplay.exe`.
- If a new version doesn't start, Farplay puts the previous one back.
- Updates come only from this project's GitHub releases. A copy you build yourself doesn't update.
- **ESP32:** firmware isn't updated by Farplay.

Every push to `main` is built, tested and released by GitHub Actions.

## Lag
- The lag meter covers ping, buffering and decoding. It can't see the capture card's own delay.
- A 1080p60 mode over USB 3 is best. If only 30 fps is offered, Farplay says so; the card itself is then the biggest source of lag.
- On weak connections choose Mobile or Weak. Changing quality interrupts the picture for about a second.
- `tailscale status` should say "direct" for the Thor. "relay" means traffic is taking a detour, which adds lag.

## Settings
Everything is saved in `farplay.json` beside the exe, including your login code. Delete the file to reset the code and log every device out.

## Build it yourself
Go 1.24 or newer, no other dependencies: `go build -o farplay.exe .`

Tests: `go test ./...`. To try it without hardware, run `farplay.exe -loopback` and choose "Test pattern" in setup.

The WebRTC code here (DTLS, SRTP, SCTP) is written from scratch and has not had a security audit. Keep it on your home network or Tailscale.
