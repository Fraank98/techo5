#!/bin/sh
# Keep the factory echo canceller across reboots. Expects the package at /run/factory-aec.tar.gz and
# the wrapper at /run/techo5-aec.new; both are checked against the SHA-256 given on the command line.
set -eu
[ "$#" = 2 ] || { echo "usage: install-persistent.sh PACKAGE_SHA256 WRAPPER_SHA256" >&2; exit 2; }
PKG=/data/techo5-linux/factory-aec.tar.gz
check() { [ "$(sha256sum "$1" | cut -d' ' -f1)" = "$2" ] || { echo "ABORT: $1 does not match $2" >&2; exit 1; }; }
check /run/factory-aec.tar.gz "$1"
check /run/techo5-aec.new "$2"
cp /run/factory-aec.tar.gz "$PKG.part" && sync && check "$PKG.part" "$1"
mv -f "$PKG.part" "$PKG"
if [ ! -e /usr/local/bin/techo5-aec.pre-factory ]; then
    cp /usr/local/bin/techo5-aec /usr/local/bin/techo5-aec.pre-factory
fi
cp /run/techo5-aec.new /usr/local/bin/techo5-aec.part && chmod 755 /usr/local/bin/techo5-aec.part
check /usr/local/bin/techo5-aec.part "$2"
mv -f /usr/local/bin/techo5-aec.part /usr/local/bin/techo5-aec
sync
rm -f /run/factory-aec.tar.gz /run/techo5-aec.new
echo "Factory AEC kept on userdata; the wrapper unpacks it into /run on the first start after a boot."
echo OK
