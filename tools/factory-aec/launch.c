#define _GNU_SOURCE
#include <grp.h>
#include <stdio.h>
#include <sys/prctl.h>
#include <unistd.h>

int main(int argc, char **argv) {
    if (argc < 2 || argc > 4) {
        fprintf(stderr, "usage: factory-aec-launch <root> [output-gain-db [dump-mb]]\n");
        return 1;
    }
    if (chroot(argv[1]) || chdir("/") || setgroups(0, NULL) ||
        setgid(65534) || setuid(65534) || prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0)) {
        perror("factory-aec isolation"); return 1;
    }
    char *args[] = {"/out/factory-aec", NULL};
    char gain[40], dump[40];
    snprintf(gain, sizeof gain, "FACTORY_AEC_GAIN_DB=%.8s", argc >= 3 ? argv[2] : "0");
    snprintf(dump, sizeof dump, "FACTORY_AEC_DUMP_MB=%.4s", argc == 4 ? argv[3] : "0");
    char *env[] = {"LD_PRELOAD=/out/stubs/libshm.so:/out/stubs/liblipc.so:/out/stubs/libcommon_time_client.so:/out/liblogshim.so", gain, dump, NULL};
    execve(args[0], args, env);
    perror("factory-aec exec"); return 1;
}
