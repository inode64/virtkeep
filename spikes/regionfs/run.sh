#!/usr/bin/env bash
# Uso: run.sh [escala]
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
w=$(mktemp -d)
pid=""
cleanup() {
	[[ -z $pid ]] || kill -TERM "$pid" 2>/dev/null || true
	wait
	rm -rf "$w"
}
trap cleanup EXIT
export RESTIC_REPOSITORY=$w/repo RESTIC_PASSWORD=prueba RESTIC_CACHE_DIR=$w/cache

fail() { echo "FALLO: $*" >&2; exit 1; }

args=(-size 4194304 -n 64) n=64 changed=3
if [[ ${1:-} == escala ]]; then
	args=(-size 2048 -n 262144 -step 256) n=262144 changed=1024
fi

(cd "$here" && CGO_ENABLED=0 go build -o "$w/regionfs" .)
mkdir "$w/m"
restic init -q

mount_tree() {
	# El hijo puede tardar en abrir el log y dejar visible el «listo» del montaje anterior.
	: >"$w/log"
	"$w/regionfs" "$@" "${args[@]}" "$w/m" 2>"$w/log" &
	pid=$!
	until grep -q listo "$w/log"; do kill -0 "$pid" || fail "no se pudo montar"; sleep .05; done
}
umount_tree() {
	kill -TERM "$pid"
	wait "$pid"
	pid=
}
backup() { (cd "$w" && restic backup -q --no-scan --ignore-inode --tag "files=$n" "$@" m 2>/dev/null); }
last() { restic snapshots --json | jq -r ".[-1]|$1"; }

mount_tree
backup --force
umount_tree
full=$(last .id)

mount_tree -inc
backup --parent "$full"
inc=$(last .id)
[[ $(last .summary.files_unmodified) == $((n - changed)) ]] || fail "regiones reutilizadas: $(last .summary.files_unmodified)"
[[ $(last .summary.total_files_processed) == "$n" ]] || fail "el incremental no está completo"
echo "incremental: $changed regiones leídas de $n en $(last '(.summary.backup_end|sub("\\..*";"Z")|fromdate) - (.summary.backup_start|sub("\\..*";"Z")|fromdate)' 2>/dev/null || echo '?') s"

if [[ ${1:-} != escala ]]; then
	rc=0
	backup --force || rc=$?
	[[ $rc == 3 ]] || fail "sin snapshot padre se esperaba el código 3 y salió $rc"
	partial=$(last .id)
	[[ $(last .summary.total_files_processed) -lt $n ]] || fail "el snapshot incompleto no se detecta"
	umount_tree
	echo "sin padre: código 3 y snapshot incompleto detectado"

	restic forget -q --prune "$full" "$partial"
	restic restore -q "$inc" --target "$w/r" >/dev/null
	find "$w/r" -type f -print0 | sort -z | xargs -0 cat | cmp - <("$w/regionfs" -inc "${args[@]}") || fail "el disco restaurado es distinto"
	restic check -q >/dev/null 2>&1 || fail "restic check"
	echo "tras borrar los demás snapshots: disco restaurado idéntico"
else
	umount_tree
fi
echo CORRECTO
