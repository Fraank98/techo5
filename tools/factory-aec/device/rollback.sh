#!/bin/sh
set -eu
sed -i 's/"cancel_engine": "factory"/"cancel_engine": "webrtc"/' /data/misc/echolocal/state.json
echo "Echo canceller set back to WebRTC; it applies when echod restarts."
echo OK
