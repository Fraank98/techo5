# Factory AEC

An ARM helper for the factory VoIP echo cancellation chain, for a live trial.
Its offsets apply only to libasp.so from Fire OS 6.5.7.5 (NS6575/8349).
Amazon's libraries come from the unit's own factory image and are not in this repository.

Build from the worktree root with `sh tools/factory-aec/run-build.sh`.
The build requires Docker, the `cannoli-factory-root` volume and
`/tmp/frankenasp-src/repo`; it writes `bin/factory-aec/factory-aec.tar.gz`.

Each stdin block contains 320 signed 16-bit little-endian microphone samples
followed by 320 reference samples. Each stdout block contains 320 processed
samples in the same format. After an input gap over 300 ms, 1024 output samples
are muted. Diagnostics go to stderr.

The build retunes the chain's `AFE.cfg` for far-field use (`tune-afe.sh`): the
gain control is held at its ceiling and the echo suppressor runs its loud-volume
tuning. The script stops if the factory file is not the one it was measured on.

On the device the installer creates `/dev/urandom` and `/proc/self/exe` inside
the chroot; no `/sys` entries are needed.

`device/install.sh` installs the chain into `/run` for one boot.
`device/install-persistent.sh` keeps it across reboots: the chain is unpacked
once into `/data/techo5-linux/factory-aec` (about 12 MB) with the diagnostic ring
off (`dump-mb` 0), and the `techo5-aec` wrapper starts it from there. echod gives
the helper one second to answer, so nothing is unpacked at boot. A chain installed
into `/run/factory-aec` for one boot takes precedence.
