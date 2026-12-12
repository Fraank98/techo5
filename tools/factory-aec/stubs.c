extern long syscall(long, ...);

#ifdef STUB_SHM
int shm_open(const char *name, int oflag, int mode) {
    (void)oflag; (void)mode;
    return (int)syscall(385, name ? name : "shm", 0);
}
int shm_unlink(const char *name) { (void)name; return 0; }
#endif

#ifdef STUB_LIPC
static int handle;
void *LipcOpenEx(const char *service, int *code) {
    (void)service;
    if (code) *code = 0;
    return &handle;
}
void LipcClose(void *lipc) { (void)lipc; }
#define LIPC_OK(name) int name(void) { return 0; }
LIPC_OK(LipcCreateAndSendEvent)
LIPC_OK(LipcCreateAndSendEventWithParameters)
LIPC_OK(LipcGetIntParam)
LIPC_OK(LipcGetStringParam)
LIPC_OK(LipcRegisterIntProperties)
LIPC_OK(LipcRegisterStringProperties)
LIPC_OK(LipcSetStringProperty)
LIPC_OK(LipcSubscribeExt)
LIPC_OK(LipcUnregisterProperty)
LIPC_OK(LipcUnsubscribeExt)
#endif

#ifdef STUB_TIME
struct timespec32 { int sec, nsec; };
void local_clock_ctor(void *self) __asm__("_ZN7android10LocalClockC1Ev");
int local_clock_init_check(void *self) __asm__("_ZN7android10LocalClock9initCheckEv");
long long local_clock_time(void *self) __asm__("_ZN7android10LocalClock12getLocalTimeEv");
unsigned long long local_clock_freq(void *self) __asm__("_ZN7android10LocalClock12getLocalFreqEv");
void local_clock_ctor(void *self) { (void)self; }
int local_clock_init_check(void *self) { (void)self; return 0; }
long long local_clock_time(void *self) {
    (void)self;
    struct timespec32 ts = {0, 0};
    (void)syscall(263, 1, &ts);
    return (long long)ts.sec * 1000000LL + ts.nsec / 1000;
}
unsigned long long local_clock_freq(void *self) { (void)self; return 1000000ULL; }
#endif
