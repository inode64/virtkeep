#!/usr/bin/env bash
# Compares virtkeep with virtnbdbackup: two identical machines without a system, the same writes and the same disk for
# the results. It uses a private session daemon of libvirt, so it needs neither root nor the machines of the host.
#
# Usage: benchmark.sh DIRECTORY [ROUNDS]
#
#   VIRTKEEP        program to measure (default bin/virtkeep)
#   VIRTNBDBACKUP   command that runs virtnbdbackup; the directory must be visible in the same path
#   DATA            MiB with data in each of the two disks, half of it compressible (default 1536)
set -euo pipefail

here=$(cd "$(dirname "$0")/.." && pwd)
mkdir -p "$1"
work=$(mktemp -d "$1/bench.XXXXXX")
rounds=${2:-3}
virtkeep=${VIRTKEEP:-$here/bin/virtkeep}
read -ra other <<<"${VIRTNBDBACKUP:-virtnbdbackup}"
data=${DATA:-1536}

# The path of a Unix socket has a limit of 107 bytes.
runtime=$(mktemp -d /tmp/vkb.XXXX)
export XDG_RUNTIME_DIR=$runtime XDG_CONFIG_HOME=$work/config XDG_DATA_HOME=$work/data XDG_CACHE_HOME=$work/cache
export LIBVIRT_DEFAULT_URI=qemu:///session RESTIC_PASSWORD=benchmark LC_ALL=C

# Invoked by the trap.
# shellcheck disable=SC2329
finish() {
	# An interrupted run can find the daemon already dead, but never its machines.
	pkill -F "$runtime/libvirt/qemu/run/keep.pid" 2>/dev/null || true
	pkill -F "$runtime/libvirt/qemu/run/nbd.pid" 2>/dev/null || true
	[[ -z ${daemon:-} ]] || kill "$daemon" 2>/dev/null || true
	wait
	rm -rf "$work" "$runtime"
}
trap finish EXIT

# fill writes random data in the first half and text in the second one, and leaves the rest of the disk empty.
fill() {
	truncate -s "$((4 * data))M" "$1"
	openssl enc -aes-128-ctr -nosalt -pass "pass:$2" -pbkdf2 </dev/zero 2>/dev/null |
		dd of="$1" bs=1M count=$((data / 2)) iflag=fullblock conv=notrunc status=none || true
	{ seq -f "%.0f a line of text of the benchmark" 1 1000000000 || true; } 2>/dev/null |
		dd of="$1" bs=1M count=$((data / 2)) seek="$data" iflag=fullblock conv=notrunc status=none || true
}

machine() {
	local disk
	for disk in vda vdb; do
		qemu-img convert -O qcow2 "$work/$disk.raw" "$work/$1-$disk.qcow2"
	done
	cat >"$work/$1.xml" <<XML
<domain type='kvm'><name>$1</name><memory unit='MiB'>64</memory><vcpu>2</vcpu>
<os><type arch='x86_64' machine='q35'>hvm</type></os><devices>
<disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='$work/$1-vda.qcow2'/><target dev='vda'/></disk>
<disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='$work/$1-vdb.qcow2'/><target dev='vdb'/></disk>
</devices></domain>
XML
	virsh -q define "$work/$1.xml"
	virsh -q start "$1"
}

# change makes the same writes in both machines: 128 MiB together and 256 blocks of 64 KiB all over the data.
change() {
	local name index disk=/machine/peripheral/virtio-disk1/virtio-backend orders
	head -c 128M /dev/urandom >"$work/news"
	for name in keep nbd; do
		orders="qemu-monitor-command $name --hmp 'qemu-io -d $disk \"write -s $work/news $((data / 4))M 128M\"'"
		for ((index = 0; index < 256; index++)); do
			orders+="; qemu-monitor-command $name --hmp"
			orders+=" 'qemu-io -d $disk \"write -s $work/news $((index * data * 4))k 64k\"'"
		done
		# The monitor answers nothing, or the error of the command without failing.
		virsh -q "$orders" >"$work/log"
		if grep . "$work/log" >&2; then
			exit 1
		fi
	done
}

# It runs a command and writes the processor time and the memory of its largest process.
usage='import resource, subprocess, sys
code = subprocess.call(sys.argv[2:])
used = resource.getrusage(resource.RUSAGE_CHILDREN)
open(sys.argv[1], "w").write(f"{used.ru_utime + used.ru_stime} {used.ru_maxrss}")
sys.exit(code)'

# measure prints what one command needed.
measure() {
	local label=$1 name=$2 target=$3 emulator before after start end size job
	shift 3
	emulator=$(cat "$runtime/libvirt/qemu/run/$name.pid")
	size=$(du -sm "$target" 2>/dev/null | cut -f1)
	before=$(cut -d ' ' -f 14,15 "/proc/$emulator/stat")
	start=$EPOCHREALTIME
	python3 -c "$usage" "$work/time" "$@" >"$work/log" 2>&1 || {
		cat "$work/log" >&2
		exit 1
	}
	end=$EPOCHREALTIME
	after=$(cut -d ' ' -f 14,15 "/proc/$emulator/stat")
	job=$(virsh domjobinfo "$name" --completed | awk '/Time elapsed:/ {print $3}')
	awk -v label="$label" -v start="$start" -v end="$end" -v job="$job" -v before="$before" -v after="$after" \
		-v usage="$(cat "$work/time")" -v size="$(($(du -sm "$target" | cut -f1) - ${size:-0}))" 'BEGIN {
			split(usage, u, " "); split(before, b, " "); split(after, a, " ")
			printf "%-20s %7.1f %7.1f %7.1f %7.1f %8d %8d\n", label, end - start, job / 1000, u[1],
				(a[1] + a[2] - b[1] - b[2]) / 100, u[2] / 1024, size }'
}

keep() {
	RESTIC_REPOSITORY=$work/repository measure "virtkeep $1" keep "$work/repository" \
		"$virtkeep" backup -config "$work/keep.yaml" keep
}

nbd() {
	mkdir -p "$work/nbd" "$work/scratch"
	measure "virtnbdbackup $1" nbd "$work/nbd" "${other[@]}" -U qemu:///session -d nbd -l "$1" -o "$work/nbd" \
		--compress --scratchdir "$work/scratch" --socketfile "$runtime/nbd.sock"
}

virtqemud --timeout 0 >"$work/daemon.log" 2>&1 &
daemon=$!
until virsh version >/dev/null 2>&1; do
	kill -0 "$daemon" 2>/dev/null || {
		cat "$work/daemon.log" >&2
		exit 1
	}
	sleep .1
done

fill "$work/vda.raw" first
fill "$work/vdb.raw" second
machine keep
machine nbd
printf 'libvirt: {uri: "qemu:///session", socket: %s}\nbackup: {directory: %s, scratch_reserve: 1MiB}\n' \
	"$runtime/libvirt/virtqemud-sock" "$work/keep" >"$work/keep.yaml"
chmod 600 "$work/keep.yaml"

printf '%-20s %7s %7s %7s %7s %8s %8s\n' '' total job cpu qemu rss stored
printf '%-20s %7s %7s %7s %7s %8s %8s\n' '' s s s s MiB MiB

for ((round = 1; round <= rounds; round++)); do
	rm -rf "$work/nbd" "$work/repository"
	for name in keep nbd; do
		virsh -q checkpoint-list "$name" --name | while read -r checkpoint; do
			[[ -z $checkpoint ]] || virsh -q checkpoint-delete "$name" "$checkpoint" </dev/null >/dev/null
		done
	done
	RESTIC_REPOSITORY=$work/repository restic init -q

	# The one that goes first finds a colder cache.
	if ((round % 2)); then
		keep full
		nbd full
	else
		nbd full
		keep full
	fi
	change
	keep inc
	nbd inc
	change
	nbd inc
	keep inc
done
