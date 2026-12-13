#!/bin/sh
# Keep the factory echo canceller across reboots, unpacked on userdata. Expects the package at
# /run/factory-aec.tar.gz and the wrapper at /run/techo5-aec.new, both checked against the SHA-256
# given on the command line. Run while echod is stopped.
set -eu
[ "$#" = 2 ] || { echo "usage: install-persistent.sh PACKAGE_SHA256 WRAPPER_SHA256" >&2; exit 2; }
DIR=/data/techo5-linux/factory-aec
check() { [ "$(sha256sum "$1" | cut -d' ' -f1)" = "$2" ] || { echo "ABORT: $1 does not match $2" >&2; exit 1; }; }
check /run/factory-aec.tar.gz "$1"
check /run/techo5-aec.new "$2"
rm -rf "$DIR.new"
mkdir -p "$DIR.new"
tar xzf /run/factory-aec.tar.gz -C "$DIR.new"
[ -x "$DIR.new/launch" ] || { echo "ABORT: package has no launch" >&2; exit 1; }
[ -e "$DIR.new/root/dev/urandom" ] || mknod "$DIR.new/root/dev/urandom" c 1 9
chmod 666 "$DIR.new/root/dev/urandom"
mkdir -p "$DIR.new/root/proc/self" "$DIR.new/root/dump" && chmod 777 "$DIR.new/root/dump"
ln -sf /out/factory-aec "$DIR.new/root/proc/self/exe"
echo 0 > "$DIR.new/gain-db"
echo 0 > "$DIR.new/dump-mb"
sync
rm -rf "$DIR.old"
[ ! -e "$DIR" ] || mv "$DIR" "$DIR.old"
mv "$DIR.new" "$DIR"
rm -rf "$DIR.old" /data/techo5-linux/factory-aec.tar.gz
if [ ! -e /usr/local/bin/techo5-aec.pre-factory ]; then
    cp /usr/local/bin/techo5-aec /usr/local/bin/techo5-aec.pre-factory
fi
cp /run/techo5-aec.new /usr/local/bin/techo5-aec.part && chmod 755 /usr/local/bin/techo5-aec.part
check /usr/local/bin/techo5-aec.part "$2"
mv -f /usr/local/bin/techo5-aec.part /usr/local/bin/techo5-aec
sync
rm -f /run/factory-aec.tar.gz /run/techo5-aec.new
echo "Factory AEC kept unpacked in $DIR; the wrapper starts it from there after a reboot."
echo OK
