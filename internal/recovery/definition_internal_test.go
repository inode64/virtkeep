package recovery

import (
	"slices"
	"strings"
	"testing"

	"github.com/beevik/etree"
)

const (
	oldUUID = "6f1c1f3e-0000-4000-8000-000000000001"
	oldMAC  = "52:54:00:aa:bb:cc"

	// It has every part that refers to something of the original machine.
	original = `<domain type='kvm' id='7' xmlns:qemu='http://libvirt.org/schemas/domain/qemu/1.0'>
  <name>web</name>
  <uuid>` + oldUUID + `</uuid>
  <genid>43dc0cf8-809b-4adb-9bea-a9abb5f3d90e</genid>
  <sysinfo type='smbios'><system><entry name='serial'>s1</entry>
  <entry name='uuid'>` + oldUUID + `</entry></system></sysinfo>
  <os firmware='efi'><nvram type='file'><source file='/old/web_VARS.fd'/></nvram></os>
  <devices>
    <disk type='network' device='disk'>
      <driver name='qemu' type='qcow2' discard='unmap' discard_no_unref='on'>
        <metadata_cache><max_size unit='bytes'>1048576</max_size></metadata_cache>
      </driver>
      <auth username='u'><secret type='ceph' uuid='x'/></auth>
      <source protocol='rbd' name='old/web'/>
      <backingStore type='file'><source file='/old/base.qcow2'/></backingStore>
      <target dev='vda' bus='virtio'/>
      <serial>keep-me</serial>
    </disk>
    <disk type='file' device='disk'><source file='/old/scratch.qcow2'/><target dev='vdb'/></disk>
    <disk type='file' device='cdrom'><source file='/old/install.iso'/><target dev='sda'/><readonly/></disk>
    <interface type='bridge'><mac address='` + oldMAC + `'/><source bridge='br0'/></interface>
    <tpm model='tpm-crb'><backend type='emulator'><source type='dir' path='/old/tpm'/></backend></tpm>
    <hostdev mode='subsystem' type='scsi'><source protocol='iscsi' name='iqn.old/web/1'/></hostdev>
    <hostdev mode='subsystem' type='usb'><source><vendor id='0x1234'/></source></hostdev>
    <memory model='nvdimm'><source><path>/old/nvdimm</path></source><target><size unit='KiB'>524288</size></target>
    </memory>
    <memory model='dimm'><target><size unit='KiB'>524287</size></target></memory>
    <pstore backend='acpi-erst'><path>/old/pstore</path><size unit='KiB'>8</size></pstore>
    <vsock model='virtio'><cid auto='no' address='3'/></vsock>
  </devices>
  <qemu:commandline><qemu:arg value='-s'/></qemu:commandline>
</domain>`
)

func newLayout(name string) *layout {
	return &layout{
		directory:   "/new",
		format:      FormatQCOW2,
		name:        name,
		disks:       []string{"vda"},
		firmware:    true,
		tpm:         true,
		implicitTPM: false,
	}
}

func relocated(t *testing.T, name string) (*etree.Element, string) {
	t.Helper()

	text, missing, err := newLayout(name).relocate(original)
	if err != nil {
		t.Fatal(err)
	}

	for index, part := range []string{"vdb", "sda", "SCSI", "/old/nvdimm", "failure log"} {
		if len(missing) != 5 || !strings.Contains(missing[index], part) {
			t.Errorf("missing = %q, want %s", missing, part)
		}
	}

	document := etree.NewDocument()

	err = document.ReadFromString(text)
	if err != nil || document.Root() == nil {
		t.Fatalf("the result is not XML: %v", err)
	}

	return document.Root(), text
}

func TestRelocate(t *testing.T) {
	t.Parallel()

	root, text := relocated(t, "")

	// Two machines that write to the same disk destroy it, so not even one reference can remain.
	if strings.Contains(text, "/old/") || strings.Contains(text, "old/web") || strings.Contains(text, "<auth") ||
		strings.Contains(text, "iqn.old") {
		t.Errorf("the definition refers to the original machine:\n%s", text)
	}

	for path, want := range map[string]string{
		"name": "web", "uuid": oldUUID, "os/nvram": "/new/nvram.fd", "devices/disk/serial": "keep-me",
	} {
		if element := root.FindElement(path); element == nil || element.Text() != want {
			t.Errorf("%s is not %q:\n%s", path, want, text)
		}
	}

	for _, want := range []string{
		`<source file="/new/vda.qcow2"/>`, `type="qcow2" discard="unmap"`, "<metadata_cache>", oldMAC, `path="/new/tpm"`,
		`<hostdev mode="subsystem" type="usb">`, `<memory model="dimm">`, `<qemu:arg value="-s"/>`, `xmlns:qemu=`,
		`address="3"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the definition does not have %s:\n%s", want, text)
		}
	}

	if strings.Contains(text, "43dc0cf8") || root.SelectAttr("id") != nil {
		t.Errorf("the generation or the number of the running machine did not change:\n%s", text)
	}
}

// TestHostParts keeps what only the original host has, because the machine does not start without it.
func TestHostParts(t *testing.T) {
	t.Parallel()

	const parts = `<kernel>/boot/k</kernel><initrd>/boot/i</initrd><dtb>/boot/d</dtb>`

	definition := strings.NewReplacer("<nvram", parts+"<nvram", "<source type='dir' path='/old/tpm'/>",
		"<source type='dir' path='/old/tpm'/><encryption secret='x'/>").Replace(original)

	text, missing, err := newLayout("").relocate(definition)
	if err != nil {
		t.Fatal(err)
	}

	for _, part := range []string{"/boot/k", "/boot/i", "/boot/d", "secret"} {
		if !strings.Contains(text, part) || !strings.Contains(strings.Join(missing, "\n"), part) {
			t.Errorf("%s is not in %q or not in the definition:\n%s", part, missing, text)
		}
	}
}

// TestRelocateRaw checks that a disk that is not qcow2 any more loses the options that libvirt only accepts for it.
func TestRelocateRaw(t *testing.T) {
	t.Parallel()

	converted := newLayout("")
	converted.format = FormatRaw

	text, _, err := converted.relocate(original)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(text, "metadata_cache") || strings.Contains(text, "discard_no_unref") ||
		!strings.Contains(text, `type="raw" discard="unmap"`) {
		t.Errorf("libvirt would reject the disk:\n%s", text)
	}
}

func TestRelocateCopy(t *testing.T) {
	t.Parallel()

	root, text := relocated(t, "copy")

	if strings.Contains(text, oldUUID) || strings.Contains(text, oldMAC) || strings.Contains(text, `address="3"`) {
		t.Errorf("the copy has the identity of the original:\n%s", text)
	}

	name, identifier := root.SelectElement("name"), root.SelectElement("uuid")
	repeated := root.FindElement("sysinfo/system/entry[@name='uuid']")

	if name == nil || identifier == nil || repeated == nil {
		t.Fatalf("the copy has no identity:\n%s", text)
	}

	if name.Text() != "copy" || len(identifier.Text()) != len(oldUUID) || repeated.Text() != identifier.Text() {
		t.Errorf("wrong identity:\n%s", text)
	}
}

func TestRelocateRejects(t *testing.T) {
	t.Parallel()

	const other = "<domain><devices><disk><target dev='vdb'/></disk></devices></domain>"

	for _, definition := range []string{"", "<domain", "<domain/>", "<network><devices/></network>", other} {
		_, _, err := newLayout("").relocate(definition)
		if err == nil {
			t.Errorf("%q was accepted", definition)
		}
	}
}

func TestRepeatedDiskCannotStandInForAnother(t *testing.T) {
	t.Parallel()

	both := newLayout("")
	both.disks = append(both.disks, "vdb")
	duplicate := strings.Replace(original, "dev='vdb'", "dev='vda'", 1)

	_, _, err := both.relocate(duplicate)
	if err == nil {
		t.Error("two references to vda hid the missing vdb")
	}
}

// TestRelocateWithoutState checks that the machine gets new UEFI variables and TPM instead of the ones of the original.
func TestRelocateWithoutState(t *testing.T) {
	t.Parallel()

	incomplete := newLayout("")
	incomplete.firmware, incomplete.tpm = false, false

	text, missing, err := incomplete.relocate(original)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(text, "/old/") || strings.Contains(text, "nvram.fd") || strings.Contains(text, "/new/tpm") {
		t.Errorf("the definition refers to files that do not exist or are not its own:\n%s", text)
	}

	if len(missing) != 7 {
		t.Errorf("missing = %q", missing)
	}
}

func TestMACsAreRandom(t *testing.T) {
	t.Parallel()

	addresses := []string{randomMAC(), randomMAC(), randomMAC()}
	slices.Sort(addresses)

	if len(slices.Compact(addresses)) == 1 || !strings.HasPrefix(addresses[0], "52:54:00:") {
		t.Errorf("addresses = %q", addresses)
	}
}

func TestImplicitTPM(t *testing.T) {
	t.Parallel()

	const source = "<source type='dir' path='/old/tpm'/>"

	for _, test := range []struct {
		source   string
		state    bool
		implicit bool
	}{
		{source, true, false},
		{"<source type='file' path='/old/state'/>", true, false},
		{"", true, true},
		{"", false, false},
	} {
		places := newLayout("")
		places.tpm = test.state

		_, _, err := places.relocate(strings.Replace(original, source, test.source, 1))
		if err != nil || places.implicitTPM != test.implicit {
			t.Errorf("%+v: implicit=%t, %v", test, places.implicitTPM, err)
		}
	}
}
