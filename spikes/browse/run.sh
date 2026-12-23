#!/usr/bin/env bash
set -euo pipefail
export PATH=$PATH:/sbin:/usr/sbin
here=$(cd "$(dirname "$0")" && pwd)
w=$(mktemp -d)
mpid=""
rpid=""
cleanup() {
	[[ -z $mpid ]] || kill -TERM "$mpid" 2>/dev/null || true
	[[ -z $mpid ]] || wait "$mpid" || true
	[[ -z $rpid ]] || kill -INT "$rpid" 2>/dev/null || true
	wait
	rm -rf "$w"
}
trap cleanup EXIT
export RESTIC_REPOSITORY=$w/repo RESTIC_PASSWORD=prueba RESTIC_CACHE_DIR=$w/cache
size=$((1024 * 1024 * 1024))

(cd "$here" && CGO_ENABLED=0 go build -o "$w/browse" .)
mkdir -p "$w"/{src/etc,src/home,restic,v}
echo version-1 >"$w/src/etc/app.conf"
head -c 100M /dev/urandom >"$w/src/home/datos.bin"
truncate -s "$size" "$w/d.img"
mke2fs -q -t ext4 -d "$w/src" "$w/d.img"
restic init -q

snapshot() {
	local t=$w/st/disks/vda/00000 f
	rm -rf "$w/st"
	mkdir -p "$t"
	split -b 4M -d -a 8 "$w/d.img" "$t/"
	for f in "$t"/*; do if cmp -s -n 4194304 "$f" /dev/zero; then rm "$f"; fi; done
	(cd "$w/st" && restic backup -q .)
}
snapshot
echo version-2 >"$w/nuevo"
debugfs -w -R 'rm /etc/app.conf' "$w/d.img" 2>/dev/null
debugfs -w -R "write $w/nuevo /etc/app.conf" "$w/d.img" >/dev/null 2>&1
snapshot

restic mount "$w/restic" >/dev/null 2>&1 &
rpid=$!
for _ in {1..100}; do [[ -d $w/restic/ids ]] && break; sleep .1; done

v=0
for id in $(restic snapshots --json | jq -r '.[].short_id'); do
	v=$((v + 1))
	"$w/browse" "$w/restic/ids/$id/disks/vda" "$w/v" "$size" 2>"$w/log" &
	mpid=$!
	until grep -q listo "$w/log"; do kill -0 "$mpid"; sleep .05; done
	got=$(debugfs -R 'cat /etc/app.conf' "$w/v/vda.raw" 2>/dev/null)
	kill -TERM "$mpid"
	wait "$mpid"
	mpid=
	echo "copia $v: app.conf=$got $(grep regiones "$w/log")"
	[[ $got == "version-$v" ]] || { echo "FALLO: se esperaba version-$v" >&2; exit 1; }
done
[[ $v == 2 ]] || { echo "FALLO: se esperaban dos copias" >&2; exit 1; }
echo CORRECTO
