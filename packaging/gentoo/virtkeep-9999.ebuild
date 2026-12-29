# Copyright 1999-2026 Gentoo Authors
# Distributed under the terms of the GNU General Public License v2

EAPI=8

inherit go-module optfeature shell-completion systemd

DESCRIPTION="Continuous backups of libvirt virtual machines in a restic repository"
HOMEPAGE="https://github.com/inode64/virtkeep"

if [[ ${PV} == *9999 ]] ; then
	inherit git-r3
	EGIT_REPO_URI="https://github.com/inode64/virtkeep.git"
else
	SRC_URI="https://github.com/inode64/virtkeep/archive/v${PV}.tar.gz -> ${P}.tar.gz"
	KEYWORDS="~amd64"
fi

LICENSE="Apache-2.0"
# Dependent licenses
LICENSE+=" BSD BSD-2 ISC MIT"
SLOT="0"

RDEPEND="
	>=app-backup/restic-0.17.1
	>=app-emulation/libvirt-7.6.0[qemu]
	sys-fs/fuse:3
"
BDEPEND=">=dev-lang/go-1.27.5"

src_unpack() {
	if [[ ${PV} == *9999 ]] ; then
		git-r3_src_unpack
		go-module_live_vendor
	else
		default
	fi
}

src_configure() {
	go-module_src_configure
}

src_compile() {
	local version=v${PV}
	[[ ${PV} == *9999 ]] && version=${EGIT_VERSION:0:12}

	emake build VERSION="${version}"
}

src_test() {
	ego test ./...
}

src_install() {
	dobin bin/virtkeep
	systemd_dounit packaging/systemd/*
	newbashcomp cmd/virtkeep/virtkeep.bash virtkeep

	local DOCS=( README.md README.es.md CHANGELOG.md SECURITY.md docs/COMPATIBILITY.md examples )
	einstalldocs
	docompress -x /usr/share/doc/${PF}/examples
}

pkg_postinst() {
	optfeature "browsing the files of a backup" "app-emulation/libguestfs[fuse]"
}
