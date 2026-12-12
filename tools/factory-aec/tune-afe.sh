#!/bin/sh
# Retunes the factory voice chain (AFE.cfg) for a speaker that listens from across a room.
# Each change was measured on an Echo Dot 5th gen, on the unit and on a recording of a conversation
# with it (2026-12-09). It stops if the factory file is not the one these were measured on.
set -eu
cfg=$1
grep -q '"minGaindB" : -20,' "$cfg"
grep -q '"aecVssSumTh"       : 60,' "$cfg"

# The gain control: held at its ceiling (32 dB with the constant gain). Left free it drops by up to
# 26 dB on a loud sound near the unit and stays there through any length of silence, so a voice from
# across the room then comes out at -50 dBFS instead of -24 until it has spoken for some 8 s. The
# compressor after it still holds loud sounds at -18 dBFS.
sed -i -E '0,/"minGaindB" : -20,/s//"minGaindB" : 12,/' "$cfg"

# The echo suppressor: the tuning of the highest volume for every volume, and the canceller's
# convergence check on (40, as the factory comment says). The chain is never told the volume and runs
# the most permissive column, written for an echo far under the voice; here the echo is 5 to 12 dB
# over it. Together they took the reply that came through as a voice from 2.0 s to 0.8 s of a 19 s
# stretch of replies, with the user's voice over a reply untouched. At 20 the check also shut out a
# word said over a reply.
sed -i -E \
    -e 's/"aecVssSumTh"( *): 60,/"aecVssSumTh"\1: 40,/' \
    -e '/"Frequency Masking RES":/,/"Recursive Magnitude Estimation NR":/s/\[[^]]*, *([^], ]+) *\]/[\1, \1, \1, \1, \1, \1, \1, \1, \1, \1]/' \
    "$cfg"

grep -q '"minGaindB" : 12,' "$cfg"
grep -q '"aecVssSumTh"       : 40,' "$cfg"
[ "$(grep -c '"dtdDecisionTh" *: \[0.2, 0.2, 0.2, 0.2, 0.2, 0.2, 0.2, 0.2, 0.2, 0.2\]' "$cfg")" = 2 ]
