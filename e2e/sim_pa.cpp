// Simulated board: Pokémon Automation's real firmware-side packet layer + a small model of its command queue.
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <deque>
#include <string>
#include <fcntl.h>
#include <poll.h>
#include <pty.h>
#include <termios.h>
#include <unistd.h>
#include "Common/PABotBase2/ReliableConnectionLayer/PABotBase2FW_ReliableStreamConnection.h"
#include "Common/PABotBase2/Controllers/PABotBase2_Controller_NS_WiredController.h"
#include "Common/PABotBase2/Controllers/PABotBase2_Controller_NS1_OemController.h"
using namespace PokemonAutomation; using namespace PokemonAutomation::PABotBase2;
static int fd, noise;
static double wall(){timespec t;clock_gettime(CLOCK_REALTIME,&t);return t.tv_sec*1e3+t.tv_nsec/1e6;}
struct Uart:UnreliableStreamConnectionPolling{
 static void hurt(void*d,size_t n){for(size_t i=0;noise&&i<n;i++)if(rand()%noise==0)((uint8_t*)d)[i]^=1<<rand()%8;}
 size_t unreliable_send(const void*d,size_t n)noexcept override{uint8_t b[300];memcpy(b,d,n);hurt(b,n);return write(fd,b,n);}
 size_t unreliable_recv(void*d,size_t n,const WallDuration&t)noexcept override{pollfd p{fd,POLLIN,0};int ms=std::chrono::duration_cast<Milliseconds>(t).count();if(poll(&p,1,ms)<=0||!(p.revents&POLLIN)){if(p.revents&POLLHUP)usleep(1000);return 0;}ssize_t r=read(fd,d,n);if(r<=0)return 0;hurt(d,r);return r;}
};
struct Out{unsigned buttons=0;int hat=8,a[4]={128,128,128,128};bool operator==(const Out&)const=default;};
struct Cmd{uint8_t id;unsigned ms;Out o;};
static FILE*lg;static Out shown;
static void show(const Out&o){if(o==shown)return;shown=o;fprintf(lg,"%.2f %04x %d %d %d %d %d\n",wall(),o.buttons,o.hat,o.a[0],o.a[1],o.a[2],o.a[3]);fflush(lg);}
static Out from(const NintendoSwitch::OemController_State0x30_Buttons&b){Out o;
 int m3[]={0,3,1,2,-1,-1,5,7},m4[]={8,9,11,10,12,13,-1,-1};
 for(int i=0;i<8;i++){if(b.button3>>i&1&&m3[i]>=0)o.buttons|=1<<m3[i];if(b.button4>>i&1&&m4[i]>=0)o.buttons|=1<<m4[i];}
 if(b.button5>>6&1)o.buttons|=1<<4;if(b.button5>>7&1)o.buttons|=1<<6;
 int y=(b.button5&1)-(b.button5>>1&1),x=(b.button5>>2&1)-(b.button5>>3&1);int h[3][3]={{7,0,1},{6,8,2},{5,4,3}};o.hat=h[y+1][x+1];
 const uint8_t*j=b.left_joystick;for(int k=0;k<2;k++,j=b.right_joystick){int X=j[0]|(j[1]&15)<<8,Y=j[1]>>4|j[2]<<4;o.a[k*2]=(X+8)/16>255?255:(X+8)/16;int v=(Y+8)/16;o.a[k*2+1]=v==128?128:256-v>255?255:256-v;}
 return o;}
int main(int c,char**v){
 uint32_t mode=strtoul(v[2],0,16);noise=c>3?atoi(v[3]):0;int s;char nm[99];termios t{};cfmakeraw(&t);openpty(&fd,&s,nm,&t,0);puts(nm);fflush(stdout);lg=fopen(v[1],"w");
 Uart u;ReliableStreamConnectionFW link(u);std::string in;std::deque<Cmd>q;bool replace=false,running=false;double end=0;
 auto ret=[&](uint8_t op,uint8_t id,const void*d,size_t n){std::string m(4+n,0);uint16_t l=m.size();memcpy(&m[0],&l,2);m[2]=op;m[3]=id;memcpy(&m[4],d,n);if(!link.reliable_send_all_or_nothing(m.data(),m.size()))fprintf(stderr,"send failed\n");};
 double modeAt=0;uint32_t next=0;
 for(;;){
  link.run_recv_events(std::chrono::milliseconds(1));link.run_send_events(std::chrono::milliseconds(0));
  char b[512];size_t n=link.reliable_recv(b,sizeof b);in.append(b,n);
  while(in.size()>=4){uint16_t l;memcpy(&l,in.data(),2);if(l<4){fprintf(stderr,"corrupt stream\n");return 1;}if(in.size()<l)break;std::string m=in.substr(0,l);in.erase(0,l);uint8_t op=m[2],id=m[3];uint32_t r;
   switch(op){
   case PABB2_MESSAGE_OPCODE_PROTOCOL_VERSION:r=PABB2_MESSAGE_PROTOCOL_VERSION;ret(0x12,id,&r,4);break;
   case PABB2_MESSAGE_OPCODE_READ_CONTROLLER_MODE:ret(0x12,id,&mode,4);break;
   case PABB2_MESSAGE_OPCODE_CHANGE_CONTROLLER_MODE:if(l!=8)return 2;memcpy(&next,&m[4],4);modeAt=wall()+300;break;
   case PABB2_MESSAGE_OPCODE_REQUEST_STATUS:{uint8_t z[12]={};memcpy(z,&mode,4);if(mode==0x1100){z[4]=7;ret(0x14,id,z,12);}else if(mode){z[4]=1;ret(0x14,id,z,5);}else ret(0x14,id,z,4);break;}
   case PABB2_MESSAGE_OPCODE_CQ_CANCEL:if(l!=4)return 2;q.clear();running=false;replace=false;show(Out());break;
   case PABB2_MESSAGE_OPCODE_CQ_REPLACE_ON_NEXT:if(l!=4)return 2;replace=true;break;
   case PABB2_MESSAGE_CMD_NS_WIRED_CONTROLLER_STATE:case PABB2_MESSAGE_CMD_NS1_OEM_CONTROLLER_BUTTONS:{
    bool pro=op==PABB2_MESSAGE_CMD_NS1_OEM_CONTROLLER_BUTTONS;
    if(pro!=(mode==0x1100)||l!=(pro?sizeof(Message_Command_NS1_OemController_Buttons):sizeof(pabb2_Message_Command_NS_WiredController_State))){fprintf(stderr,"bad command\n");return 2;}
    Cmd k{id,0,{}};if(pro){auto*x=(Message_Command_NS1_OemController_Buttons*)m.data();k.ms=x->milliseconds;k.o=from(x->buttons);}else{auto*x=(pabb2_Message_Command_NS_WiredController_State*)m.data();k.ms=x->milliseconds;auto&p=x->report;k.o.buttons=p.buttons0|p.buttons1<<8;k.o.hat=p.dpad_byte;k.o.a[0]=p.left_joystick_x;k.o.a[1]=p.left_joystick_y;k.o.a[2]=p.right_joystick_x;k.o.a[3]=p.right_joystick_y;}
    if(replace){q.clear();running=false;replace=false;}q.push_back(k);if(q.size()>200){fprintf(stderr,"queue overflow\n");return 2;}break;}
   default:fprintf(stderr,"unknown op %x\n",op);return 2;}
  }
  double now=wall();if(modeAt&&now>modeAt){mode=next;modeAt=0;}
  if(running&&now>=end){uint32_t ts=now;uint8_t id=q.front().id;q.pop_front();running=false;ret(0x43,id,&ts,4);}
  if(!running){if(!q.empty()){running=true;end=now+q.front().ms;show(q.front().o);}else show(Out());}
 }}
