#pragma once
#include <cstdint>
#include <cstddef>
void onReport(const void*, size_t);
struct USBHIDDevice { virtual uint16_t _onGetDescriptor(uint8_t*){return 0;} };
struct USBHID { bool addDevice(USBHIDDevice*d,uint16_t n){uint8_t b[256]; return d&&n<=sizeof b;} void begin(){} bool ready(){return true;} bool SendReport(uint8_t,const void*p,size_t n,uint32_t){onReport(p,n);return true;} };
