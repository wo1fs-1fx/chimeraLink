// Package fakeblender is a stand-in for Blender in ChimeraLink's tests: a shell script
// that answers --version, the GPU probe, pack.py and setup.py with -f the way
// ChimeraLink's scripts make the real Blender answer (docs/SPEC.md §9). Only tests
// import it.
//
// Environment variables change what it does: FAKE_VERSION (the version it reports),
// FAKE_START, FAKE_END, FAKE_STEP (the scene's frames), FAKE_UNPACKED (JSON strings
// listed as files that aren't packed), FAKE_PACK_FAIL (pack.py fails), FAKE_NOTE (a note
// from setup.py), FAKE_SLEEP (seconds per frame), FAKE_FAIL_AT (the frame where it
// fails), FAKE_SKIP (a frame it doesn't write) and FAKE_LOG (a file that gets each -f
// argument).
package fakeblender

import (
	"os"
	"path/filepath"
)

// Script is the fake Blender (a POSIX shell script).
const Script = `#!/bin/sh
for a in "$@"; do
  if [ "$a" = "--version" ]; then
    echo "Blender ${FAKE_VERSION:-5.2.5}"
    echo "	build date: 2026-01-01"
    exit 0
  fi
done
script=""; frames=""; blend=""; after=""
while [ $# -gt 0 ]; do
  case "$1" in
    --python) script="$2"; shift 2;;
    --python-exit-code) shift 2;;
    -f) frames="$2"; shift 2;;
    --) shift; after="$*"; break;;
    -b|-Y|--factory-startup) shift;;
    *) [ -z "$blend" ] && blend="$1"; shift;;
  esac
done
case "$script" in
  *probe.py)
    echo 'CHIMERALINK DEVICES ["Fake GPU with OptiX"]'
    exit 0;;
  *pack.py)
    set -- $after
    mode="$1"; out="$2"; info="$3"
    [ -n "$FAKE_PACK_FAIL" ] && { echo "Error: the file is damaged"; exit 3; }
    if [ "$mode" = pack ]; then cp "$blend" "$out" || exit 1; fi
    printf '{"version":"5.2","scene":"Scene","frame_start":%s,"frame_end":%s,"frame_step":%s,"engine":"CYCLES","format":"PNG","media_type":"IMAGE","warnings":[],"unpacked":[%s]}' \
      "${FAKE_START:-1}" "${FAKE_END:-3}" "${FAKE_STEP:-1}" "${FAKE_UNPACKED:-}" > "$info"
    echo "CHIMERALINK PACKED"
    exit 0;;
  *setup.py)
    out=$(sed -n 's/.*"out_dir":"\([^"]*\)".*/\1/p' "$after")
    echo "CHIMERALINK BLENDER 5.2.5"
    echo "CHIMERALINK ENGINE CYCLES"
    echo "CHIMERALINK DEVICE Fake GPU with OptiX"
    [ -n "$FAKE_NOTE" ] && echo "CHIMERALINK NOTE $FAKE_NOTE"
    echo "CHIMERALINK READY"
    echo "$frames" >> "${FAKE_LOG:-/dev/null}"
    IFS=,
    for item in $frames; do
      a=${item%%..*}; b=${item##*..}
      n=$a
      while [ "$n" -le "$b" ]; do
        echo "CHIMERALINK START $n"
        echo "00:00.10  render           | Fra: $n | Mem: 1M | Sample 1/2"
        [ -n "$FAKE_SLEEP" ] && sleep "$FAKE_SLEEP"
        if [ "$n" = "$FAKE_FAIL_AT" ]; then echo "Error: the fake GPU broke"; exit 1; fi
        if [ "$n" != "$FAKE_SKIP" ]; then
          name=$(printf 'frame_%07d.png' "$n")
          printf 'picture %s' "$n" > "$out/$name"
          echo "CHIMERALINK FRAME $n $name"
        fi
        n=$((n+1))
      done
    done
    echo "Error: Not freed memory blocks: 2, total unfreed memory 0.000122 MB"
    exit 0;;
esac
echo "fake blender: unknown call: $*" >&2
exit 2
`

// Write writes the fake Blender as an executable named "blender" into dir and returns
// its path.
func Write(dir string) (string, error) {
	p := filepath.Join(dir, "blender")
	if err := os.WriteFile(p, []byte(Script), 0o755); err != nil {
		return "", err
	}
	return p, nil
}
