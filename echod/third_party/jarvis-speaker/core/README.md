# Shared Jarvis speaker core

This directory is the canonical Go implementation of behavior shared by Jarvis
speaker adapters. It contains no production credentials, private addresses,
wake-word models, recorded audio or runtime state.

## Packages

- `jarvisv6`: the Italian V6 wake pipeline, including the primary, phonetic,
  temporal and conversation gates and their causal PCM history.
- `casavoice`: authenticated native Casa Voice transport, heartbeat commands,
  bidirectional WebRTC audio and the generation-owned conversation `Engine`.
  The engine completes the buffered first turn through Mimir, preserves RTP
  fallback, and handles provider VAD, playback drain, follow-ups and Stop.
- `mwwfront`, `tflite`, `audio`, `vec`: portable audio/runtime primitives used by
  those adapters.

The Echo Plus and Cannoli must expose the same wake handoff and conversation
semantics. Changes to wake acceptance, buffering, VAD, interruption, follow-up
or command routing belong here, with conformance tests, not in one device's
adapter alone.

## Verification

```sh
go test ./core/...
python3 -m unittest -v tests.test_cannoli_voice_conformance
```

The ordinary suite uses no provider and no credentials. It includes synthetic
TFLite kernel checks, V6 gate replays, certificate pinning, and a real local
Pion loopback for microphone and playback audio.

Two optional hardware/provider suites are intentionally explicit:

- `JARVIS_V6_MODEL_DIR` points to a private directory containing the six V6
  runtime models. It enables their numerical self-checks; no model is read by
  default.
- `CASA_VOICE_URL`, `CASA_VOICE_TOKEN`, `CASA_VOICE_PIN` and `CASA_VOICE_WAV`
  enable a provider integration test. This may incur provider charges and is
  never part of normal CI.

## Adapter boundary

Adapters supply hardware capture/playback, physical privacy, device enrollment
and lifecycle. They must not invent a different wake threshold policy, drop the
initial wake buffer, disable physical privacy, execute provider tool calls on the
speaker, or silently truncate buffered input. New behavior lands here first and
is then deployed to both supported endpoints from the same source commit.
