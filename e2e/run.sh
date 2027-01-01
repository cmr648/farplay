#!/usr/bin/env bash
# Linux end-to-end tests: real Chrome as the Thor, simulated ESP32s on a virtual serial port.
# Needs: go, g++ (C++23), ffmpeg, google-chrome, python3 with playwright.
# Usage: e2e/run.sh [path to a clone of github.com/PokemonAutomation/Arduino-Source]
set -euo pipefail
cd "$(dirname "$0")"
(cd .. && go vet . && GOOS=windows go vet . && go test . && go build -o /tmp/farplay .)
g++ -std=c++17 -Wall -DFARPLAY_HOST_TEST -Imock -I../firmware/farplay_pad -o sim sim.cpp -lutil
check() { echo "== $*"; "$@" 2>&1 | tee /tmp/e2e.out | grep -E "PASS|FAIL|ALL OK|Error|ms:" || true; ! grep -qE "^FAIL|^FAILURES|Traceback" /tmp/e2e.out; }
check python3 e2e.py 0
if [ -n "${1:-}" ]; then
  R=$(cd "$1" && pwd); D=$R/Common/PABotBase2/ReliableConnectionLayer
  g++ -std=c++23 -O1 -msse4.2 -w -I"$R" -o sim_pa sim_pa.cpp "$D"/PABotBase2FW_ReliableStreamConnection.cpp "$D"/PABotBase2_PacketSender.cpp \
    "$D"/PABotBase2_PacketParser.cpp "$D"/PABotBase2_StreamCoalescer.cpp $(ls "$R"/Common/CRC32/*.c* | grep -v AVR) -lutil
  check python3 e2e.py 0 1100      # Pro Controller mode
  check python3 e2e.py 0 1000      # wired controller mode
  check python3 e2e.py 2 1100 400  # packet loss and serial noise
fi
check python3 install.py x
check python3 upd.py
echo "Everything passed"
