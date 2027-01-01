// Serial frames from the PC: A5 5A type buttonsLo buttonsHi hat lx ly rx ry crc8
#pragma once
#include <stdint.h>
#include <string.h>

struct __attribute__((packed)) PadReport {
  uint16_t buttons;
  uint8_t hat, lx, ly, rx, ry, vendor;
};
static const PadReport NEUTRAL = {0, 8, 128, 128, 128, 128, 0};

enum { FRAME_NONE = 0, FRAME_INPUT = 1, FRAME_HELLO = 2 };

struct PadParser {
  PadReport report = NEUTRAL;
  uint8_t buf[11];
  uint8_t n = 0;

  static uint8_t crc8(const uint8_t *p, int len) {
    uint8_t c = 0;
    while (len--) {
      c ^= *p++;
      for (int i = 0; i < 8; i++) c = c & 0x80 ? (uint8_t)(c << 1) ^ 7 : (uint8_t)(c << 1);
    }
    return c;
  }

  int feed(uint8_t b) {
    if (n == 0 && b != 0xA5) return FRAME_NONE;
    if (n == 1 && b != 0x5A) { n = b == 0xA5; return FRAME_NONE; }
    buf[n++] = b;
    if (n < 11) return FRAME_NONE;
    n = 0;
    if (crc8(buf + 2, 8) != buf[10]) return FRAME_NONE;
    if (buf[2] == FRAME_INPUT) {
      report.buttons = (uint16_t)(buf[3] | buf[4] << 8);
      report.hat = buf[5];
      report.lx = buf[6]; report.ly = buf[7]; report.rx = buf[8]; report.ry = buf[9];
      report.vendor = 0;
      return FRAME_INPUT;
    }
    return buf[2] == FRAME_HELLO ? FRAME_HELLO : FRAME_NONE;
  }
};
