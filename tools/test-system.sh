#!/bin/sh
# Runs the integration tests as root, with a system libvirt daemon where QEMU runs as another user.
#
#   tools/test-system.sh TEST_BINARY [ARGUMENTS]
#
# Everything happens in private mount and process namespaces: the daemon of the host, its domains, its files and its
# devices are hidden, and all the processes end with the tests, also when they are interrupted.
set -eu

[ "$(id -u)" -eq 0 ] || { echo 'This script needs root.' >&2; exit 2; }
[ "$#" -ge 1 ] || { echo "Usage: $0 TEST_BINARY [ARGUMENTS]" >&2; exit 2; }

if [ "$1" != --inside ]; then
	exec unshare --mount --propagation private --pid --fork --kill-child --mount-proc "$0" --inside "$@"
fi
shift

# As systemd does, so that a QEMU process that has already started sees the file systems mounted later. It only shares them
# with the namespaces created from this one.
mount --make-rshared /

# The user that emulates the TPM keeps its certificate authority here.
authority=/var/lib/swtpm-localca
owner=$(stat -c %u:%g "$authority" 2>/dev/null || echo 0:0)

# An empty /run also hides D-Bus. Without it libvirt cannot ask systemd to manage its processes, which would go wrong
# here because the numbers of these processes mean something else outside. For the same reason, it must not find the
# control groups. The rest of /var/lib stays because guestmount needs the list of installed packages.
for directory in /run /var/log /var/cache /var/lib/libvirt "$authority" /etc/libvirt; do
	[ -d "$directory" ] || mkdir -p "$directory"
	mount -t tmpfs -o mode=755 tmpfs "$directory"
done
# The configuration of the host can name its real repository.
if [ -d /etc/virtkeep ]; then
	mount -t tmpfs -o mode=755 tmpfs /etc/virtkeep
fi
umount -R -l /sys/fs/cgroup 2>/dev/null || true

# libvirt creates and deletes device nodes, and the devices of the host are the same ones in every namespace.
mkdir /run/dev
mount -t tmpfs -o mode=755 tmpfs /run/dev
for device in null zero full random urandom tty ptmx kvm fuse; do
	cp -a "/dev/$device" /run/dev/
done
mkdir -p /run/dev/pts /run/dev/shm
mount -t devpts -o newinstance,ptmxmode=0666,mode=620 devpts /run/dev/pts
mount -t tmpfs -o mode=1777 tmpfs /run/dev/shm
ln -s /proc/self/fd /run/dev/fd
# libvirt would look for this mount point, and create its directories in the one of the host.
umount /dev/hugepages 2>/dev/null || true
mount --rbind /run/dev /dev

mkdir -p /run/libvirt /run/lock /var/cache/libvirt /var/log/libvirt
chown "$owner" "$authority"
echo 'auth_unix_rw = "none"' >/etc/libvirt/virtqemud.conf
: >/etc/libvirt/virtkeep-lab

virtlogd -d
virtstoraged -d
virtqemud -d
for _ in 1 2 3 4 5 6 7 8 9 10; do
	virsh -c qemu:///system version >/dev/null 2>&1 && break
	sleep 1
done
virsh -c qemu:///system version

status=0
"$@" || status=$?
exit "$status"
