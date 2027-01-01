package hypervisor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"uuid"

	"github.com/digitalocean/go-libvirt"
)

const (
	testDisk  = "vda"
	secondary = "vdb"
	thirdDisk = "vdc"
)

func TestSelectDisks(t *testing.T) {
	t.Parallel()

	const (
		unrecorded = "vde"

		system = `<disk type="file" device="disk"><driver type="qcow2"/><target dev="vda"/></disk>`
		data   = `<disk type="block"><driver type="qcow2"/><target dev="vdb"/></disk>`
		cdrom  = `<disk type="file" device="cdrom"><driver type="raw"/><target dev="sda"/><readonly/></disk>`
		shared = `<disk type="file" device="disk"><driver type="raw"/><target dev="vdc"/><readonly/></disk>`
		raw    = `<disk type="file" device="disk"><driver type="raw"/><target dev="` + unrecorded + `"/></disk>`
		floppy = `<disk type="file" device="floppy"><driver type="raw"/><target dev="fda"/></disk>`
		// The machine writes to the device of the host.
		lun = `<disk type="block" device="lun"><driver type="raw"/><target dev="sdb"/></disk>`
		// The test excludes this one.
		excluded = `<disk type="file" device="disk"><driver type="raw"/><target dev="vdd"/></disk>`
		user     = `<disk type="vhostuser" device="disk"><driver type="raw"/><target dev="vdf"/></disk>`
		cluster  = `<disk type="block" device="disk"><driver type="raw"/><target dev="vdg"/><shareable/></disk>`
	)

	parse := func(disks ...string) (Domain, error) {
		var domain Domain

		domain.XML = "<domain><devices>" + strings.Join(disks, "") + "</devices></domain>"
		err := domain.parse("", DiskSelection{Include: nil, Exclude: []string{"vdd"}}, nil)

		return domain, err
	}

	cases := map[string]struct {
		err     error
		devices []string
		disks   []string
		whole   []string
		omitted int
	}{
		"left out":       {nil, []string{system, cdrom, shared, floppy, data}, []string{testDisk, secondary}, nil, 3},
		"excluded":       {nil, []string{system, excluded}, []string{testDisk}, nil, 1},
		"one raw":        {nil, []string{system, raw}, []string{testDisk, unrecorded}, []string{unrecorded}, 0},
		"only raw":       {nil, []string{raw}, []string{unrecorded}, []string{unrecorded}, 0},
		"direct orders":  {errUnsupported, []string{system, lun}, []string{testDisk}, nil, 0},
		"other program":  {errUnsupported, []string{system, user}, []string{testDisk}, nil, 0},
		"other machines": {errUnsupported, []string{system, cluster}, []string{testDisk}, nil, 0},
		"no disks":       {errNoDisks, []string{cdrom}, nil, nil, 1},
	}

	for name, test := range cases {
		got, err := parse(test.devices...)
		if !errors.Is(err, test.err) || !slices.Equal(got.Disks, test.disks) || !slices.Equal(got.Whole, test.whole) ||
			len(got.Omitted) != test.omitted {
			t.Errorf("%s: disks = %v, whole %v, without %v, %v", name, got.Disks, got.Whole, got.Omitted, err)
		}
	}
}

func TestIncludedDisks(t *testing.T) {
	t.Parallel()

	const definition = `<domain><devices>
 <disk device="disk"><driver type="qcow2"/><target dev="vda"/></disk>
 <disk device="disk"><driver type="raw"/><target dev="vdb"/></disk>
 <disk device="disk"><target dev="vdc"/><shareable/></disk>
 <disk device="cdrom"><target dev="sda"/><readonly/></disk>
 </devices></domain>`

	cases := map[string]struct {
		wantErr                error
		include, exclude, want []string
	}{
		"one":           {nil, []string{testDisk}, nil, []string{testDisk}},
		"domain order":  {nil, []string{secondary, testDisk}, nil, []string{testDisk, secondary}},
		"excluded wins": {nil, []string{secondary, testDisk}, []string{secondary}, []string{testDisk}},
		"all excluded":  {errNoDisks, []string{testDisk}, []string{testDisk}, nil},
		"missing":       {errMissingDisk, []string{testDisk, "vdd"}, nil, nil},
		"read only":     {errMissingDisk, []string{testDisk, "sda"}, nil, nil},
		"unsafe":        {errUnsupported, []string{testDisk, thirdDisk}, nil, nil},
	}

	for name, test := range cases {
		var domain Domain

		domain.XML = definition
		selection := DiskSelection{Include: test.include, Exclude: test.exclude}

		err := domain.parse("", selection, nil)
		if !errors.Is(err, test.wantErr) || (err == nil && !slices.Equal(domain.Disks, test.want)) {
			t.Errorf("%s: disks %v, error %v, want %v, %v", name, domain.Disks, err, test.want, test.wantErr)
		}
	}
}

func TestRecords(t *testing.T) {
	t.Parallel()

	var domain Domain

	domain.Disks, domain.Whole = []string{testDisk, secondary}, []string{secondary}
	if !domain.Records(testDisk) || domain.Records(secondary) || !domain.Checkpointed() {
		t.Error("the first disk has a record, and it is enough for a checkpoint")
	}

	domain.Whole = domain.Disks
	if domain.Checkpointed() {
		t.Error("a checkpoint needs a disk with a record")
	}
}

func parseDomain(system, devices, labels string) (Domain, error) {
	const disk = `<disk><driver type="qcow2"/><target dev="vda"/></disk>`

	var domain Domain

	domain.UUID = uuid.Max()
	domain.XML = "<domain id='1'><os>" + system + "</os><devices>" + disk + devices + "</devices>" + labels + "</domain>"
	err := domain.parse("/swtpm", DiskSelection{}, nil)

	return domain, err
}

func TestParseFirmware(t *testing.T) {
	t.Parallel()

	firmware := map[string]string{
		"": "",
		"<nvram template='/t' format='qcow2'>/n/vars.fd</nvram>":                   "/n/vars.fd",
		"<nvram type='file' format='raw'>\n <source file='/n/vars.fd'/>\n</nvram>": "/n/vars.fd",
		"<varstore template='/t' path='/n/vars.json'/>":                            "/n/vars.json",
	}
	for system, want := range firmware {
		domain, err := parseDomain(system, "", "")
		if err != nil || domain.Firmware != want {
			t.Errorf("%s: firmware = %q, %v, want %q", system, domain.Firmware, err, want)
		}
	}

	_, err := parseDomain("<nvram type='network'><source protocol='iscsi' name='x'/></nvram>", "", "")
	if !errors.Is(err, errFirmware) {
		t.Errorf("remote firmware gave %v, want errFirmware", err)
	}
}

func TestExtractTags(t *testing.T) {
	t.Parallel()

	const xmlDoc = `<domain type="kvm">
  <title>Web server virtkeep:prod,</title>
  <description>Primary host virtkeep:daily; virtkeep:prod virtkeep:</description>
  <metadata>
    <vk:tags xmlns:vk="https://github.com/inode64/virtkeep">
      <vk:tag>critical</vk:tag>
      <vk:tag> daily </vk:tag>
    </vk:tags>
  </metadata>
  <devices><disk type="file" device="disk"><driver type="qcow2"/><target dev="vda"/></disk></devices>
</domain>`

	disks, tags, err := parseMachine(xmlDoc, DiskSelection{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	want := []string{"critical", "daily", "prod"}
	if len(disks) != 1 || !slices.Equal(tags, want) {
		t.Errorf("disks=%d tags=%v, want 1 and %v", len(disks), tags, want)
	}
}

// TestParseOtherStorage checks that the backup says what it does not have.
func TestParseOtherStorage(t *testing.T) {
	t.Parallel()

	for devices, want := range map[string]string{
		"<hostdev mode='subsystem' type='usb'/>":                                        "",
		"<hostdev mode='subsystem' type='scsi'/>":                                       "SCSI",
		"<memory model='dimm'><target/></memory>":                                       "",
		"<memory model='nvdimm'><source><path>/x</path></source></memory>":              "/x",
		"<filesystem type='mount'><source dir='/srv/x'/><target dir='x'/></filesystem>": "/srv/x",
		"<pstore backend='acpi-erst'><path>/x</path></pstore>":                          "failure log",
		"<tpm><backend type='emulator'><encryption secret='x'/></backend></tpm>":        "secret",
	} {
		domain, err := parseDomain("", devices, "")
		if err != nil || (len(domain.Omitted) == 1) != (want != "") ||
			!strings.Contains(strings.Join(domain.Omitted, ""), want) {
			t.Errorf("%s: omitted %q, %v, want %q", devices, domain.Omitted, err, want)
		}
	}
}

func TestParseSharedDirectories(t *testing.T) {
	t.Parallel()

	const devices = `<filesystem type="mount"><source dir="/srv/files"/><target dir="files"/></filesystem>
		<filesystem type="mount"><driver type="virtiofs"/><source socket="/run/a.sock"/><target dir="assets"/></filesystem>
		<filesystem type="mount"><driver type="virtiofs"/><source socket="/run/b.sock"/><target dir="media"/></filesystem>`

	domain, err := parseDomain("", devices, "")
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		"the shared directory /srv/files, because it is not a disk",
		`the shared directory tagged "assets", because it is not a disk`,
		`the shared directory tagged "media", because it is not a disk`,
	}
	if !slices.Equal(domain.Omitted, want) {
		t.Errorf("omitted %q, want %q", domain.Omitted, want)
	}
}

func TestParseBootFiles(t *testing.T) {
	t.Parallel()

	domain, err := parseDomain("<kernel>/b/k</kernel><initrd>/b/i</initrd><dtb>/b/d</dtb><cmdline>x</cmdline>", "", "")
	if err != nil || len(domain.Omitted) != 3 {
		t.Fatalf("omitted %q, %v, want the three files", domain.Omitted, err)
	}

	for index, path := range []string{"/b/k", "/b/i", "/b/d"} {
		if !strings.Contains(domain.Omitted[index], path) {
			t.Errorf("omitted %q, want %s", domain.Omitted[index], path)
		}
	}
}

func TestParseTPM(t *testing.T) {
	t.Parallel()

	backends := map[string]string{
		"<tpm><backend type='emulator' version='2.0'/></tpm>":                          "/swtpm/" + uuid.Max().String(),
		"<tpm><backend type='emulator'><source type='dir' path='/x'/></backend></tpm>": "/x",
		"<tpm><backend type='passthrough'><device path='/dev/tpm0'/></backend></tpm>":  "",
	}
	for devices, want := range backends {
		domain, err := parseDomain("", devices, "")
		if err != nil || domain.TPM != want || (len(domain.Omitted) == 0) != (want != "") {
			t.Errorf("%s: TPM = %q, omitted %v, %v, want %q", devices, domain.TPM, domain.Omitted, err, want)
		}
	}
}

func TestParseAppArmor(t *testing.T) {
	t.Parallel()

	for definition, want := range map[string]string{
		"<seclabel type='dynamic' model='apparmor' relabel='yes'><label>libvirt-1</label></seclabel>": "libvirt-1",
		"<seclabel type='static' model='apparmor'><label>own</label></seclabel>":                      "",
		"<seclabel type='none' model='apparmor'/>":                                                    "",
		"<seclabel type='dynamic' model='selinux'><label>x</label></seclabel>":                        "",
	} {
		domain, err := parseDomain("", "", definition)
		if err != nil || domain.AppArmor != want {
			t.Errorf("%s: profile = %q, %v, want %q", definition, domain.AppArmor, err, want)
		}
	}
}

func TestParseOwner(t *testing.T) {
	t.Parallel()

	domain, err := parseDomain("", "", "<seclabel model='selinux'><label>x</label></seclabel>"+
		"<seclabel type='dynamic' model='dac' relabel='yes'><label>+77:+1022</label></seclabel>")
	if err != nil || domain.Owner == nil || *domain.Owner != (Owner{UID: 77, GID: 1022}) {
		t.Errorf("owner = %v, %v, want 77:1022", domain.Owner, err)
	}

	domain, err = parseDomain("", "", "<seclabel model='dac'><label>root:root</label></seclabel>")
	if err != nil || domain.Owner == nil || *domain.Owner != (Owner{UID: 0, GID: 0}) {
		t.Errorf("owner = %v, %v, want root", domain.Owner, err)
	}

	_, err = parseDomain("", "", "<seclabel model='dac'><label>nobody-here:x</label></seclabel>")
	if !errors.Is(err, errOwner) {
		t.Errorf("an unknown user gave %v, want errOwner", err)
	}

	// This is what libvirt says of a machine that is off, if its definition was taken when it was running.
	domain.Owner = nil
	domain.XML = `<domain><devices><disk><driver type="qcow2"/><target dev="vda"/></disk></devices>
<seclabel type='dynamic' model='dac' relabel='yes'/></domain>`

	err = domain.parse("", DiskSelection{}, nil)
	if err != nil || domain.Owner != nil {
		t.Errorf("owner = %v, %v, want none", domain.Owner, err)
	}
}

func TestBackupXML(t *testing.T) {
	t.Parallel()

	request := BackupRequest{
		Socket: "/run/a&b.sock", ScratchDirectory: "/scratch", Checkpoint: "virtkeep-2", Incremental: "virtkeep-1",
	}

	var domain Domain

	domain.Disks = []string{testDisk}

	backup, checkpoint, err := backupXML(domain, request)
	if err != nil {
		t.Fatal(err)
	}

	wantBackup := `<domainbackup mode="pull"><incremental>virtkeep-1</incremental>` +
		`<server transport="unix" socket="/run/a&amp;b.sock"></server><disks><disk name="vda" backup="yes" type="file"` +
		` exportname="vda" exportbitmap="virtkeep-vda"><scratch file="/scratch/vda.qcow2"></scratch></disk></disks>` +
		`</domainbackup>`
	if backup != wantBackup {
		t.Errorf("backup XML:\n%s\nwant:\n%s", backup, wantBackup)
	}

	wantCheckpoint := `<domaincheckpoint><name>virtkeep-2</name><disks><disk name="vda" checkpoint="bitmap"></disk>` +
		`</disks></domaincheckpoint>`
	if checkpoint != wantCheckpoint {
		t.Errorf("checkpoint XML:\n%s\nwant:\n%s", checkpoint, wantCheckpoint)
	}

	socket, err := parseBackupSocket(backup)
	if err != nil || socket != request.Socket {
		t.Errorf("parseBackupSocket() = %q, %v", socket, err)
	}

	request.Incremental = ""

	backup, _, err = backupXML(domain, request)
	if err != nil || strings.Contains(backup, "incremental") || strings.Contains(backup, "bitmap") {
		t.Errorf("a full backup asks for an incremental: %s, %v", backup, err)
	}
}

// TestForeignBackup describes the backups of other programs, which do not always have a socket.
func TestForeignBackup(t *testing.T) {
	t.Parallel()

	for description, want := range map[string]string{
		`<domainbackup mode="pull"><server transport="unix" socket="/other"/></domainbackup>`:          "/other",
		`<domainbackup mode="pull"><server transport="tcp" name="127.0.0.1" port="1"/></domainbackup>`: noSocket,
		`<domainbackup mode="push"/>`: noSocket,
	} {
		socket, err := parseBackupSocket(description)
		if err != nil || socket != want {
			t.Errorf("%s: %q, %v, want %q", description, socket, err, want)
		}
	}
}

func TestBackupXMLWithoutRecord(t *testing.T) {
	t.Parallel()

	const disk = `<disk name="vdb" backup="yes" backupmode="full" type="file" exportname="vdb">`

	var domain Domain

	domain.Disks, domain.Whole = []string{testDisk, secondary}, []string{secondary}
	request := BackupRequest{Socket: "/s", ScratchDirectory: "/s", Checkpoint: "virtkeep-2", Incremental: "virtkeep-1"}

	backup, checkpoint, err := backupXML(domain, request)
	if err != nil || !strings.Contains(backup, disk) || strings.Contains(checkpoint, secondary) {
		t.Errorf("the disk is not read whole: %s, %s, %v", backup, checkpoint, err)
	}

	request.Incremental = ""

	backup, _, err = backupXML(domain, request)
	if err != nil || strings.Contains(backup, "backupmode") {
		t.Errorf("a full backup has another mode: %s, %v", backup, err)
	}

	request.Checkpoint = ""

	_, checkpoint, err = backupXML(domain, request)
	if err != nil || checkpoint != "" {
		t.Errorf("checkpoint XML = %q, %v, want none", checkpoint, err)
	}
}

func TestParseCheckpointParent(t *testing.T) {
	t.Parallel()

	for description, want := range map[string]string{
		"<domaincheckpoint><name>x</name><parent><name>y</name></parent></domaincheckpoint>": "y",
		"<domaincheckpoint><name>x</name></domaincheckpoint>":                                "",
	} {
		info, err := parseCheckpoint(description)
		if err != nil || info.Parent != want {
			t.Errorf("parent = %q, %v, want %q", info.Parent, err, want)
		}
	}

	_, err := parseCheckpoint("<domaincheckpoint>")
	if err == nil {
		t.Error("a broken description was accepted")
	}
}

func TestCheckpointBitmaps(t *testing.T) {
	t.Parallel()

	const (
		clean   = `<disk checkpoint="bitmap" size="0"/>`
		missing = `<disk checkpoint="bitmap"/>`
		whole   = `<disk checkpoint="no"/>`
	)

	for disks, want := range map[string]bool{
		clean + whole:   true,
		clean + missing: false,
		missing:         false,
		whole:           false,
	} {
		info, err := parseCheckpoint("<domaincheckpoint><disks>" + disks + "</disks></domaincheckpoint>")
		if err != nil || info.hasBitmaps() != want {
			t.Errorf("hasBitmaps(%s) = %t, %v, want %t", disks, info.hasBitmaps(), err, want)
		}
	}
}

// TestOldQCOW2 reads the images, because their definition does not tell the version.
func TestOldQCOW2(t *testing.T) {
	t.Parallel()

	for content, want := range map[string]bool{
		"QFI\xfb\x00\x00\x00\x02 more": true,
		"QFI\xfb\x00\x00\x00\x03 more": false,
		"QFI":                          false,
	} {
		image := filepath.Join(t.TempDir(), "image")

		err := os.WriteFile(image, []byte(content), 0o600)
		if err != nil {
			t.Fatal(err)
		}

		var file, device diskSourceXML

		file.File, device.Device = image, image

		for _, source := range []diskSourceXML{file, device} {
			if got := source.isOldQCOW2(); got != want {
				t.Errorf("%q in %+v: old = %v, want %v", content, source, got, want)
			}
		}
	}

	var missing, pool diskSourceXML

	missing.File, pool.Pool, pool.Volume = "/nonexistent", "p", "v"

	if missing.isOldQCOW2() || pool.isOldQCOW2() {
		t.Error("an image that cannot be read was taken for an old one")
	}
}

func TestForeignCheckpointsAreNeverDeleted(t *testing.T) {
	t.Parallel()

	// Without a connection, any call to libvirt would panic.
	client := &Client{connection: nil, uri: "", tpmDirectory: ""}

	for _, name := range []string{"other", "", "Virtkeep-1"} {
		err := client.DiscardCheckpoint(t.Context(), Domain{}, name)
		if !errors.Is(err, errForeignCheckpoint) {
			t.Errorf("DiscardCheckpoint(%q) = %v, want errForeignCheckpoint", name, err)
		}
	}
}

func TestHasCode(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("call: %w", libvirt.Error{Code: uint32(libvirt.ErrNoDomainBackup), Message: "none"})
	if !hasCode(err, libvirt.ErrNoDomainBackup) || hasCode(err, libvirt.ErrCheckpointInconsistent) {
		t.Error("the code of a wrapped error was not recognized")
	}

	if hasCode(errNoDisks, libvirt.ErrNoDomainBackup) || hasCode(nil, libvirt.ErrNoDomainBackup) {
		t.Error("an error without a code was recognized")
	}
}

func TestFormatVersion(t *testing.T) {
	t.Parallel()

	if got := formatVersion(12_006_003); got != "12.6.3" {
		t.Errorf("formatVersion() = %q", got)
	}
}

func TestParseDisks(t *testing.T) {
	t.Parallel()

	disks, _, err := parseMachine(`<domain><devices>
<disk type="file" device="disk"><driver type="qcow2"/><source file="/images/a.qcow2"/><target dev="vda"/></disk>
<disk type="block" device="disk"><driver type="raw"/><source dev="/dev/vg/b"/><target dev="vdb"/></disk>
<disk type="volume" device="disk"><driver type="qcow2"/><source pool="p" volume="c"/><target dev="vdc"/></disk>
<disk type="file" device="cdrom"><target dev="sda"/><readonly/></disk>
<disk type="block" device="lun"><driver type="raw"/><source dev="/dev/sdz"/><target dev="sdb"/></disk>
</devices></domain>`, DiskSelection{Include: nil, Exclude: []string{thirdDisk}}, nil)
	if err != nil {
		t.Fatal(err)
	}

	want := []Disk{
		{Name: testDisk, Format: "qcow2", Source: "/images/a.qcow2", Problem: "", Size: 0, Whole: false},
		{Name: "vdb", Format: "raw", Source: "/dev/vg/b", Problem: "", Size: 0, Whole: true},
		{
			Name:    thirdDisk,
			Format:  "qcow2",
			Source:  "p/c",
			Problem: "the configuration excludes it",
			Size:    0,
			Whole:   false,
		},
		{Name: "sda", Format: "", Source: "", Problem: "the machine cannot write to it", Size: 0, Whole: false},
		{
			Name: "sdb", Format: "raw", Source: "/dev/sdz", Size: 0, Whole: false,
			Problem: "the machine sends its own orders to the device",
		},
	}
	if !slices.Equal(disks, want) {
		t.Errorf("disks = %+v\nwant %+v", disks, want)
	}
}

func TestRejectHostDevices(t *testing.T) {
	t.Parallel()

	cases := map[string]error{
		"":                                     nil,
		"<interface type='network'/>":          nil,
		"<hostdev mode='subsystem'/>":          ErrNotStartable,
		"<interface type='hostdev'/>":          ErrNotStartable,
		"<interface type='bridge'/><hostdev/>": ErrNotStartable,
		"<disk type='file'/>":                  nil,
		"<disk type='nvme'/>":                  ErrNotStartable,
	}

	for devices, want := range cases {
		err := rejectHostDevices("<domain><devices>" + devices + "</devices></domain>")
		if !errors.Is(err, want) {
			t.Errorf("%q: error = %v, want %v", devices, err, want)
		}
	}
}

func TestBackingIdentity(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	top, base := filepath.Join(directory, "top"), filepath.Join(directory, "base")

	for _, path := range []string{top, base} {
		err := os.WriteFile(path, nil, 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	var disk domainDiskXML

	err := decodeDomain(fmt.Sprintf(`<disk><driver type="qcow2"/><source file="%s"/>
<backingStore type="file"><format type="raw"/><source file="%s"/><backingStore/></backingStore></disk>`,
		top, base), &disk)
	if err != nil {
		t.Fatal(err)
	}

	before := disk.identity()
	if before == "" {
		t.Skip("the file system does not report image identity")
	}

	err = os.Rename(base, base+".old")
	if err != nil {
		t.Fatal(err)
	}

	if got := disk.identity(); got != "" {
		t.Error("a missing base image has an identity")
	}

	err = os.WriteFile(base, nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if got := disk.identity(); got == "" || got == before {
		t.Error("the replacement of the base image was missed")
	}
}

func TestDisabledDAC(t *testing.T) {
	t.Parallel()

	domain, err := parseDomain("", "", "<seclabel type='none' model='dac'/>")
	if err != nil || domain.Owner != nil {
		t.Errorf("disabled DAC: owner = %v, %v", domain.Owner, err)
	}

	_, err = parseDomain("", "", "<seclabel type='static' model='dac'/>")
	if !errors.Is(err, errOwner) {
		t.Errorf("missing static label: %v, want errOwner", err)
	}
}

func TestUnknownVolumeHasNoIdentity(t *testing.T) {
	t.Parallel()

	var domain Domain

	domain.XML = `<domain><devices><disk type="volume" device="disk">
		<driver type="qcow2"/><source pool="pool" volume="disk"/><target dev="vda"/>
		</disk></devices></domain>`

	err := domain.parse("", DiskSelection{}, func(source diskSourceXML) string {
		if source.Pool != "pool" || source.Volume != "disk" {
			t.Errorf("source %+v", source)
		}

		return ""
	})
	if err != nil || len(domain.Disks) != 1 || domain.Images[testDisk] != "" {
		t.Errorf("unresolved volume: %v, %v", domain.Images, err)
	}
}
