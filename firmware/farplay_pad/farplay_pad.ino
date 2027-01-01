/*
  Farplay pad: turns an ESP32-S3 (the two-USB-port kind) into a wired Switch controller.

  "COM"/"UART" port -> PC        "USB"/"OTG" port -> Switch 2 dock

  Arduino IDE: install "esp32 by Espressif Systems", then under Tools choose
    Board:            ESP32S3 Dev Module
    USB Mode:         USB-OTG (TinyUSB)
    USB CDC On Boot:  Disabled
    Upload Mode:      UART0 / Hardware CDC
*/
#include "pad_protocol.h"

#ifndef FARPLAY_HOST_TEST
#if !defined(CONFIG_IDF_TARGET_ESP32S3) && !defined(CONFIG_IDF_TARGET_ESP32S2)
#error "Choose ESP32S3 Dev Module under Tools > Board"
#endif
#if ARDUINO_USB_MODE
#error "Set Tools > USB Mode to USB-OTG (TinyUSB)"
#endif
#if ARDUINO_USB_CDC_ON_BOOT
#error "Set Tools > USB CDC On Boot to Disabled"
#endif
#endif
#include "USB.h"
#include "USBHID.h"

// If a future Switch update stops accepting this ID, try 0x00C1 (HORIPAD S).
static const uint16_t PAD_VID = 0x0F0D, PAD_PID = 0x0092;

static const uint8_t DESCRIPTOR[] = {
  0x05,0x01, 0x09,0x05, 0xA1,0x01,
  0x15,0x00, 0x25,0x01, 0x35,0x00, 0x45,0x01, 0x75,0x01, 0x95,0x10, 0x05,0x09, 0x19,0x01, 0x29,0x10, 0x81,0x02,   // 16 buttons
  0x05,0x01, 0x25,0x07, 0x46,0x3B,0x01, 0x75,0x04, 0x95,0x01, 0x65,0x14, 0x09,0x39, 0x81,0x42,                    // hat
  0x65,0x00, 0x95,0x01, 0x81,0x01,
  0x26,0xFF,0x00, 0x46,0xFF,0x00, 0x09,0x30, 0x09,0x31, 0x09,0x32, 0x09,0x35, 0x75,0x08, 0x95,0x04, 0x81,0x02,    // two sticks
  0x06,0x00,0xFF, 0x09,0x20, 0x95,0x01, 0x81,0x02,
  0x0A,0x21,0x26, 0x95,0x08, 0x91,0x02,
  0xC0
};

class SwitchPad : public USBHIDDevice {
  USBHID hid;
public:
  SwitchPad() {
    static bool added = false;
    if (!added) { added = true; hid.addDevice(this, sizeof(DESCRIPTOR)); }
  }
  void begin() { hid.begin(); }
  bool ready() { return hid.ready(); }
  bool send(const PadReport &r) { return hid.SendReport(0, &r, sizeof(r), 20); }
  uint16_t _onGetDescriptor(uint8_t *out) override { memcpy(out, DESCRIPTOR, sizeof(DESCRIPTOR)); return sizeof(DESCRIPTOR); }
};

static SwitchPad pad;
static PadParser parser;
static PadReport now_ = NEUTRAL, sent = NEUTRAL;
static uint32_t lastInput = 0, lastSent = 0, lastAccepted = 0;
static bool accepted = false;

void setup() {
  Serial.setRxBufferSize(1024);
  Serial.begin(921600);
  pad.begin();
  USB.VID(PAD_VID);
  USB.PID(PAD_PID);
  USB.firmwareVersion(0x0100);
  USB.manufacturerName("HORI CO.,LTD.");
  USB.productName("POKKEN CONTROLLER");
  USB.usbClass(0);
  USB.usbSubClass(0);
  USB.usbProtocol(0);
  USB.begin();
}

void loop() {
  while (Serial.available() > 0) {
    switch (parser.feed((uint8_t)Serial.read())) {
      case FRAME_INPUT:
        now_ = parser.report;
        lastInput = millis();
        break;
      case FRAME_HELLO:
        Serial.printf("FARPLAY 1 %d\n", accepted && millis() - lastAccepted < 500 ? 1 : 0);
        break;
    }
  }
  // Let go of everything if the PC goes quiet, so a held stick can't run away.
  if (millis() - lastInput > 250) now_ = NEUTRAL;

  if (memcmp(&now_, &sent, sizeof(now_)) != 0 || millis() - lastSent >= 8) {
    lastSent = millis();
    if (pad.ready() && pad.send(now_)) {
      sent = now_;
      lastAccepted = millis();
      accepted = true;
    }
  }
}
