#include "bionic_compat.h"

/* Offsets are for libasp.so from Fire OS 6.5.7.5, NS6575/8349. */
#define VA_ASP_COMMAND 0x2cc45u
#define VA_CREATE_AFE 0x4bc69u
#define VA_BUF_VTABLE 0x1fd7b8u
#define U32(off) (*(uint32_t *)((char *)afe + (off)))
#define U8(off) (*(uint8_t *)((char *)afe + (off)))

typedef struct { uint32_t reserved; int32_t full_init; char config_dir[248]; } init_info;
typedef struct {
    void *vt;
    int32_t rows, cols, total, count, interleaved;
    uint8_t owns, pad[3];
    float *data;
} afe_buf;
typedef struct { long sec, nsec; } timespec32;
extern int clock_gettime(int, timespec32 *);
extern _Noreturn void _exit(int);
extern int open(const char *, int, ...);
extern long lseek(int, long, int);

/* One dumped block: 320 microphone, 320 reference and 320 output samples. */
#define DUMP_RECORD (960 * sizeof(int16_t))
_Static_assert(sizeof(afe_buf) == 0x20, "AFE buffer layout");

static uintptr_t bias;
static void *afe;

void *create_afe(const char *path) __asm__("_Z9CreateAFEPKc");
__attribute__((visibility("default"))) void *create_afe(const char *path) {
    void *(*real)(const char *) = (void *(*)(const char *))(bias + VA_CREATE_AFE);
    return afe = real(path);
}

static void say(const char *s) { (void)write(2, s, strlen(s)); }

static float output_scale(void) {
    const char *s = getenv("FACTORY_AEC_GAIN_DB");
    float scale = 32768.0f;
    if (!s) return scale;
    int negative = *s == '-', db = 0;
    for (s += negative; *s >= '0' && *s <= '9'; s++) db = db * 10 + (*s - '0');
    for (; db > 0; db--) scale *= negative ? 0.8912509f : 1.1220185f;
    return scale;
}

/* How many blocks the diagnostic ring holds; none unless FACTORY_AEC_DUMP_MB says how large it may be. */
static unsigned dump_capacity(void) {
    const char *s = getenv("FACTORY_AEC_DUMP_MB");
    unsigned mb = 0;
    for (; s && *s >= '0' && *s <= '9'; s++) mb = mb * 10 + (unsigned)(*s - '0');
    return mb * (unsigned)(1048576 / DUMP_RECORD);
}

static void fill(afe_buf *b, float *data, int rows) {
    b->vt = (void *)(bias + VA_BUF_VTABLE);
    b->rows = rows; b->cols = 128; b->total = rows * 128; b->count = 128;
    b->interleaved = 0; b->owns = 0; b->data = data;
}

int main(void) {
    void *lib = dlopen("/system/lib/libasp.so", 2);
    if (!lib) { say("factory-aec: init failed\n"); return 1; }
    void *command = dlsym(lib, "asp_command");
    int32_t (*init)(const init_info *) = (int32_t (*)(const init_info *))dlsym(lib, "asp_parameterized_init");
    if (!command || !init) { say("factory-aec: init failed\n"); return 1; }
    bias = (uintptr_t)command - VA_ASP_COMMAND;
    static init_info info;
    strcpy(info.config_dir, "/vendor/etc/audio-algorithms/asp.cfg");
    if (init(&info) || !afe) { say("factory-aec: init failed\n"); return 1; }
    void **vt = *(void ***)afe;
    ((void (*)(void *, int))vt[0xfc / 4])(afe, 1);
    if (U32(0x704) != 128 || U32(0x710) != 128 ||
        U32(0x128 + 4) != 1 || !U8(0x1234)) {
        say("factory-aec: unsupported engine\n"); return 1;
    }

    int32_t (*voice)(void *, afe_buf *, afe_buf *, afe_buf *, void *) =
        (int32_t (*)(void *, afe_buf *, afe_buf *, afe_buf *, void *))vt[0x40 / 4];
    float mic[384], ref[128], out[128];
    afe_buf bm, br, bo;
    fill(&bm, mic, 3); fill(&br, ref, 1); fill(&bo, out, 1);
    int16_t block[640], in_mic[448], in_ref[448], output[448] = {0};
    unsigned in_count = 0, out_count = 128, mute = 0;
    int previous = 0, status = 0;
    timespec32 last = {0, 0}, now;
    float scale = output_scale();
    /* /dump/ring.raw: a count of the blocks written so far, then the latest of them in a ring. */
    unsigned capacity = dump_capacity(), dumped = 0;
    int dump = capacity ? open("/dump/ring.raw", 0x242, 0644) : -1;
    say("factory-aec: ready\n");
    for (;;) {
        size_t used = 0;
        while (used < sizeof block) {
            long got = read(0, (char *)block + used, sizeof block - used);
            if (got < 0 && errno == EINTR) continue;
            if (got < 0 || (!got && used)) { status = 1; goto done; }
            if (!got) goto done;
            used += (size_t)got;
        }
        if (clock_gettime(1, &now)) { status = 1; goto done; }
        if (previous && ((int64_t)now.sec - last.sec) * 1000000000LL +
            now.nsec - last.nsec > 300000000LL) mute = 1024;
        memcpy(in_mic + in_count, block, 320 * sizeof(int16_t));
        memcpy(in_ref + in_count, block + 320, 320 * sizeof(int16_t));
        in_count += 320;
        while (in_count >= 128) {
            for (unsigned i = 0; i < 128; i++) {
                mic[i] = mic[128+i] = mic[256+i] = in_mic[i] / 32768.0f;
                ref[i] = in_ref[i] / 32768.0f;
                out[i] = 0;
            }
            bm.count = br.count = bo.count = 128;
            (void)voice(afe, &bm, &br, &bo, 0);
            for (unsigned i = 0; i < 128; i++) {
                float v = out[i] * scale;
                if (v != v) { status = 1; goto done; }
                output[out_count++] = (int16_t)(v > 32767 ? 32767 : v < -32768 ? -32768 : v);
            }
            in_count -= 128;
            memmove(in_mic, in_mic + 128, in_count * sizeof(int16_t));
            memmove(in_ref, in_ref + 128, in_count * sizeof(int16_t));
        }
        for (unsigned i = 0; i < 320 && mute; i++, mute--) output[i] = 0;
        used = 0;
        while (used < 320 * sizeof(int16_t)) {
            long sent = write(1, (char *)output + used, 320 * sizeof(int16_t) - used);
            if (sent < 0 && errno == EINTR) continue;
            if (sent <= 0) { status = 1; goto done; }
            used += (size_t)sent;
        }
        if (dump >= 0) {
            (void)lseek(dump, (long)(sizeof dumped + (dumped % capacity) * DUMP_RECORD), 0);
            (void)write(dump, block, sizeof block);
            (void)write(dump, output, 320 * sizeof(int16_t));
            dumped++;
            (void)lseek(dump, 0, 0);
            (void)write(dump, &dumped, sizeof dumped);
        }
        if (clock_gettime(1, &last)) { status = 1; goto done; }
        previous = 1;
        out_count -= 320;
        memmove(output, output + 320, out_count * sizeof(int16_t));
    }
done:
    say(status ? "factory-aec: error\n" : "factory-aec: exit\n");
    /* asp_deinit aborts in a thread join on this build, so the process leaves without it. */
    _exit(status);
}
