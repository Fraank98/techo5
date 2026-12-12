#!/bin/sh
set -eu
mkdir -p /run/factory-aec
tar xzf /run/factory-aec.tar.gz -C /run/factory-aec
cd /run/factory-aec
[ -e root/dev/urandom ] || mknod root/dev/urandom c 1 9
chmod 666 root/dev/urandom
mkdir -p root/proc/self root/dump
chmod 777 root/dump
ln -sf /out/factory-aec root/proc/self/exe
if [ ! -e /usr/local/bin/techo5-aec.pre-factory ]; then
    cp /usr/local/bin/techo5-aec /usr/local/bin/techo5-aec.pre-factory
fi
cp /run/techo5-aec.new /usr/local/bin/techo5-aec
chmod 755 /usr/local/bin/techo5-aec
rm /run/factory-aec.tar.gz
echo "Factory AEC installed; it runs once microphone.cancel_engine is \"factory\" and echod restarts."
echo OK
