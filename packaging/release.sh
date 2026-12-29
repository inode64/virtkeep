#!/bin/sh
# Makes the assets of a release for Linux on x86-64 in a new directory: a tar.gz, a .deb and their checksums, with the
# licenses of the libraries that are inside of the program. Usage: packaging/release.sh VERSION DIRECTORY
set -eu

version=${1:?missing version}
release=${2:?missing directory}
# The names have no version, so that the links to the latest release stay the same.
name=virtkeep-linux-amd64
tree=$release/$name

# Debian versions start with a digit, and ~ sorts a pre-release such as v1.0.0-rc1 before v1.0.0. What git describe adds
# to the tag, as in v1.0.0-5-g1a2b3c4, names a later build, which + sorts after it.
debversion=$(printf '%s' "${version#v}" | sed -E 's/-([0-9]+)-(g[0-9a-f]+)/+\1.\2/; s/-dirty$/+dirty/; s/-/~/g')
case $debversion in
[0-9]*) ;;
*)
	echo "VERSION $version must be like v1.2.3" >&2
	exit 2
	;;
esac

command -v dpkg-deb >/dev/null || {
	echo "dpkg-deb is required to build the .deb package" >&2
	exit 2
}

# The date of the commit makes two builds identical.
epoch=$(git log -1 --format=%ct)

mkdir -p "$(dirname "$release")"
mkdir "$release" "$tree"
GOOS=linux GOARCH=amd64 make --no-print-directory build VERSION="$version" BUILD_DIR="$tree"

go version -m "$tree/virtkeep" | awk '$1 == "dep" { print $2 }' | while read -r module; do
	directory=$(go list -m -f '{{.Dir}}' "$module")
	mkdir -p "$tree/licenses/$module"
	find "$directory" -maxdepth 1 -type f \( -iname 'licen[cs]e*' -o -iname 'copying*' -o -iname 'notice*' \) \
		-exec install -m 644 -t "$tree/licenses/$module" {} +
	# A library without its license cannot be distributed. This only deletes an empty directory.
	if rmdir "$tree/licenses/$module" 2>/dev/null; then
		echo "$module has no license" >&2
		exit 1
	fi
done

# The .deb has what make install installs and the rule that AppArmor needs, which Debian and Ubuntu enable. It has no
# virtkeep.yaml: the example names machines and a repository that do not exist, so it goes with the documentation.
deb=$release/deb
doc=$deb/usr/share/doc/virtkeep
make --no-print-directory install BUILD_DIR="$tree" DESTDIR="$deb" PREFIX=/usr
mv "$doc/LICENSE" "$doc/copyright"
cp -R "$tree/licenses" "$doc/"
rule=etc/apparmor.d/abstractions/libvirt-qemu.d/virtkeep
install -D -m 644 packaging/apparmor/virtkeep "$deb/$rule"
install -d "$deb/etc/virtkeep" "$deb/DEBIAN"
echo "/$rule" >"$deb/DEBIAN/conffiles"
size=$(du -sk --apparent-size --exclude=DEBIAN "$deb" | cut -f1)
sed -e "s|@VERSION@|$debversion|" -e "s|@SIZE@|$size|" packaging/debian/control >"$deb/DEBIAN/control"
install -m 755 packaging/debian/postinst packaging/debian/prerm packaging/debian/postrm "$deb/DEBIAN/"
chmod -R u=rwX,go=rX "$deb"
# It will hold the password of the repository.
chmod 700 "$deb/etc/virtkeep"
SOURCE_DATE_EPOCH=$epoch dpkg-deb --root-owner-group -Zxz --build "$deb" "$release/virtkeep_amd64.deb"
rm -r "$deb"

cp -R LICENSE README.md README.es.md CHANGELOG.md SECURITY.md examples packaging/apparmor packaging/systemd "$tree/"
chmod -R u=rwX,go=rX "$tree"
tar --sort=name --owner=0 --group=0 --numeric-owner --mtime="@$epoch" -C "$release" -cf - "$name" |
	gzip -9n >"$release/$name.tar.gz"
rm -r "$tree"
(cd "$release" && sha256sum "$name.tar.gz" virtkeep_amd64.deb >SHA256SUMS)
