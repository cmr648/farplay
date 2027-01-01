#include <cstdarg>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <ctime>
#include <fcntl.h>
#include <pty.h>
#include <unistd.h>
#include <poll.h>
static int fd; 
static double wall(){timespec t;clock_gettime(CLOCK_REALTIME,&t);return t.tv_sec*1e3+t.tv_nsec/1e6;}
static double t0=wall();
unsigned long millis(){return (unsigned long)(wall()-t0);}
struct S{unsigned char b[512];int n=0,i=0;void setRxBufferSize(int){}void begin(int){}
 int available(){if(i<n)return n-i;pollfd p{fd,POLLIN,0};if(poll(&p,1,0)>0&&(p.revents&POLLIN)){n=read(fd,b,sizeof b);i=0;if(n<0)n=0;return n;}return 0;}
 int read_(){return b[i++];} int read(){return b[i++];} int read(int f,void*p,int c){return ::read(f,p,c);}
 void printf(const char*f,...){char o[99];va_list a;va_start(a,f);int c=vsnprintf(o,99,f,a);va_end(a);(void)!write(fd,o,c);}}Serial;
#include "farplay_pad.ino"
static PadReport prev;static FILE*lg;
void onReport(const void*p,size_t n){if(n!=8)abort();if(memcmp(p,&prev,8)){memcpy(&prev,p,8);fprintf(lg,"%.2f %04x %d %d %d %d %d\n",wall(),prev.buttons,prev.hat,prev.lx,prev.ly,prev.rx,prev.ry);fflush(lg);}}
int main(int c,char**v){int s;char nm[99];openpty(&fd,&s,nm,0,0);puts(nm);fflush(stdout);lg=fopen(v[1],"w");setup();for(;;){loop();usleep(500);}}
