#!/bin/sh
set -eu
apt-get update -qq >/dev/null
apt-get install -y -qq gcc-arm-linux-gnueabihf >/dev/null
CC=arm-linux-gnueabihf-gcc
LD=arm-linux-gnueabihf-ld
CR=/fasp/platforms/crown
F="-std=c11 -O2 -Wall -fno-builtin -fno-stack-protector -fno-strict-aliasing -fPIC -ffreestanding -march=armv7-a -marm -mfpu=neon -mfloat-abi=softfp -nostdinc -I$CR/src -DASP_BIONIC"
mkdir -p /out/o /out/stubs
$CC $F -c /src/factory-aec.c -o /out/o/factory-aec.o
$CC $F -c "$CR/src/bionic_entry.c" -o /out/o/entry.o
$CC $F -c "$CR/src/start32.S" -o /out/o/start.o
$CC $F -c "$CR/tools/logshim.c" -o /out/o/logshim.o
LIBGCC=$($CC -march=armv7-a -marm -mfloat-abi=softfp -print-libgcc-file-name)
$LD -m armelf_linux_eabi -pie --export-dynamic --no-undefined --hash-style=both --dynamic-linker=/system/bin/linker -z now -z relro -z noexecstack -e _start -o /out/factory-aec /out/o/factory-aec.o /out/o/entry.o /out/o/start.o -rpath-link /factory/system/lib -L/factory/system/lib -l:libdl.so -l:libc.so "$LIBGCC"
$LD -m armelf_linux_eabi -shared --hash-style=both -z noexecstack -o /out/liblogshim.so /out/o/logshim.o -L/factory/system/lib -l:libc.so "$LIBGCC"
for s in SHM:libshm.so LIPC:liblipc.so TIME:libcommon_time_client.so; do
    d=${s%%:*}; n=${s##*:}
    $CC $F -DSTUB_"$d" -c /src/stubs.c -o "/out/o/stub_$d.o"
    $LD -m armelf_linux_eabi -shared -soname "$n" --hash-style=both -z noexecstack -o "/out/stubs/$n" "/out/o/stub_$d.o" -L/factory/system/lib -l:libc.so "$LIBGCC"
done
$CC -static -Os -Wall -Wextra -Werror -o /out/launch /src/launch.c
r=$(mktemp -d)
trap 'rm -rf "$r"' EXIT
cd "$r"
mkdir -p root/system/bin root/system/lib root/vendor/etc root/out/stubs root/dev root/proc
cp /out/launch .
cp /factory/system/bin/linker root/system/bin/
cp /out/factory-aec /out/liblogshim.so root/out/
cp /out/stubs/*.so root/out/stubs/
cp -rL /factory/system/vendor/etc/audio-algorithms root/vendor/etc/
sh /src/tune-afe.sh root/vendor/etc/audio-algorithms/AFE.cfg
todo="libasp.so libdl.so libc.so"
while [ -n "$todo" ]; do
    set -- $todo; lib=$1; shift; todo="$*"
    [ ! -e "root/system/lib/$lib" ] || continue
    src="/factory/system/lib/$lib"
    if [ -f "/out/stubs/$lib" ]; then src="/out/stubs/$lib"; fi
    if [ ! -f "$src" ]; then src="/factory/system/vendor/lib/$lib"; fi
    cp -L "$src" "root/system/lib/$lib"
    deps=$(arm-linux-gnueabihf-readelf -d "$src" | awk '/NEEDED/{gsub(/[][]/,"",$NF);print $NF}')
    todo="$todo $deps"
done
chmod -R a+rX root
tar czf /out/factory-aec.tar.gz launch root
