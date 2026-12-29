package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"uuid"

	"github.com/inode64/virtkeep/internal/hypervisor"
)

// profileFrame has what surrounds a rule in the output of apparmor_parser on Debian 13. Its rules do not allow writing
// the socket: they deny it, only read it, are for other files or belong to the profile of another program.
const profileFrame = `@{HOME}=@{HOMEDIRS}/*/ /root/
@{pid}={[1-9],[1-9][0-9]}
##included <abstractions/libvirt-qemu>
profile libvirt-8d439df9-d4b3-477c-92d6-865ecdd96c0c flags=(attach_disconnected) {
  # /var/lib/virtkeep/** rw,
  network netlink raw,				# nl_sock_init_do(), netlink.c
  deny /var/lib/virtkeep/** w,
  /var/lib/virtkeep/** r,
  owner @{HOME}/.Private/** mrixwlk,
  /{dev,run}/shmpulse-shm* rwk,
  "/var/lib/libvirt/qemu/domain-1-web/{,**}" rwk,
  profile passt {
    /var/lib/virtkeep/** rw,
  }
  RULE
}
`

func TestAllowsWriting(t *testing.T) {
	t.Parallel()

	const socket = "/var/lib/virtkeep/8d439df9-d4b3-477c-92d6-865ecdd96c0c/nbd/nbd.sock"

	packaged, err := os.ReadFile("../../packaging/apparmor/virtkeep")
	if err != nil {
		t.Fatal(err)
	}

	for rule, want := range map[string]bool{
		"":                                     false,
		string(packaged):                       true,
		"/var/lib/virtkeep/** rwk,":            true,
		`owner "/var/lib/virtkeep/**" rw, # x`: true,
		"rw /var/lib/virtkeep/**,":             true,
		"/var/lib/{virtkeep,other}/*/nbd/nbd.sock w,":    true,
		"/var/lib/virtkeep/[0-9a-f]*/nbd/nbd.soc? w,":    true,
		"@{backups}/*/nbd/nbd.sock w,":                   true,
		"file,":                                          true,
		"/var/lib/virtkeep/* w,":                         false,
		"/var/lib/virtkeep/*/nbd/nbd-sock w,":            false,
		"/srv/virtkeep/*/nbd/nbd.sock w,":                false,
		"audit deny /var/lib/virtkeep/*/nbd/nbd.sock w,": false,
		"/var/lib/virtkeep/*/nbd/nbd.sock r,":            false,
		"/var/lib/virtkeep/[/nbd/nbd.sock w,":            false,
	} {
		if got := allowsWriting(strings.Replace(profileFrame, "RULE", rule, 1), socket); got != want {
			t.Errorf("allowsWriting(%q) = %v, want %v", rule, got, want)
		}
	}

	// A profile in this mode forbids nothing.
	if !allowsWriting(strings.Replace(profileFrame, "attach_disconnected", "attach_disconnected,complain", 1), socket) {
		t.Error("a profile in complain mode is reported")
	}
}

func TestDoctorAppArmor(t *testing.T) {
	programs := t.TempDir()
	values := newSettings(doctorName, t.Output())
	values.Backup.Directory = filepath.Join(t.TempDir(), "link")

	target := t.TempDir()

	err := os.Symlink(target, values.Backup.Directory)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", programs+":"+os.Getenv("PATH"))

	var domain hypervisor.Domain

	domain.UUID = uuid.New()

	// Without AppArmor nothing is run.
	err = values.checkAppArmor(t.Context(), domain)
	if err != nil {
		t.Errorf("machine without a profile: %v", err)
	}

	domain.AppArmor = "libvirt-" + domain.UUID.String()

	for _, step := range []struct {
		want   error
		script string
	}{
		{want: errAppArmor, script: "echo 'profile x {'; echo '}'"},
		// AppArmor does not see the symbolic link.
		{want: nil, script: "echo 'profile x {'; echo '" + target + "/*/nbd/nbd.sock w,'; echo '}'"},
	} {
		err = os.Rename(fakeProgram(t, step.script), filepath.Join(programs, "apparmor_parser"))
		if err != nil {
			t.Fatal(err)
		}

		err = values.checkAppArmor(t.Context(), domain)
		if !errors.Is(err, step.want) {
			t.Errorf("%s: %v, want %v", step.script, err, step.want)
		}
	}
}
