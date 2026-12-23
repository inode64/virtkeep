#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
w=$(mktemp -d)
trap 'kill "$(jobs -p)" 2>/dev/null || true; wait; rm -rf "$w"' EXIT

(cd "$here" && CGO_ENABLED=0 go build -o "$w/nbd" .)
d=$w/disco.qcow2
qemu-img create -q -f qcow2 "$d" 64M
qemu-io -c 'write -q -P 0x11 0 8M' "$d"
qemu-img bitmap --add "$d" chk1
qemu-io -c 'write -q -P 0x22 1M 64K' -c 'write -q -P 0x33 5M 128K' "$d"
timeout 30 qemu-nbd -r -f qcow2 -B chk1 -x vda -k "$w/s" "$d" &
for _ in {1..100}; do [[ -S $w/s ]] && break; sleep .05; done

"$w/nbd" "$w/s" | tee "$w/out"
dirty=$(awk '/dirty-bitmap/ && /estado=1/ {print $2, $3}' "$w/out" | tr '\n' ';')
[[ $dirty == 'off=1048576 len=65536;off=5242880 len=131072;' ]] || { echo "FALLO: bitmap inesperado: $dirty" >&2; exit 1; }
grep -q 'primer_byte=0x33' "$w/out" || { echo "FALLO: datos inesperados" >&2; exit 1; }
echo CORRECTO
