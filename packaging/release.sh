#!/bin/sh
# Makes the archive of a release for Linux on x86-64 in a new directory, with the licenses of the libraries that are
# inside of the program. Usage: packaging/release.sh VERSION DIRECTORY
set -eu

version=${1:?missing version}
release=${2:?missing directory}
name=virtkeep-$version-linux-amd64
tree=$release/$name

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

cp -R LICENSE README.md examples packaging/systemd "$tree/"
# The date of the commit makes two builds identical.
tar --sort=name --owner=0 --group=0 --numeric-owner --mtime="@$(git log -1 --format=%ct)" -C "$release" -cf - "$name" |
	gzip -9n >"$release/$name.tar.gz"
rm -r "$tree"
(cd "$release" && sha256sum "$name.tar.gz" >SHA256SUMS)
