# Pinned jarvis-speaker snapshot

`jarvis-speaker` is the canonical source of the shared Casa Voice conversation
engine. The upstream TECHO5 project and its CI cannot fetch that
private Go module without credentials, so this directory is a generated,
read-only source snapshot at the pseudo-version in `echod/go.mod`, with
one exception. `core/jarvisv6` comes from this fork's commit `9a1c7ca9`
to keep Cannoli's wake confirmation and handoff. The script requires that
commit locally and verifies both sources, including the detector tests.

Do not edit files here independently. Update them from a clean canonical
checkout, then update the required pseudo-version if the commit changed:

```sh
python3 scripts/jarvis_speaker_snapshot.py \
  --repository /path/to/jarvis-speaker --commit COMMIT
# Set github.com/Fraank98/jarvis-speaker's require to the commit pseudo-version.
cd echod && go mod tidy
```

Verify an existing snapshot against a canonical checkout:

```sh
python3 scripts/jarvis_speaker_snapshot.py \
  --repository /path/to/jarvis-speaker --commit COMMIT --check
```

The `replace` directive points only at this snapshot. Public Go dependencies
are still resolved normally. No credentials, models, audio or runtime state are
part of the snapshot. `PINNED_COMMIT` identifies the shared source and
`CANNOLI_V6` in the generator identifies the detector.
