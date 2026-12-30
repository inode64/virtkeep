package recovery

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"uuid"

	"github.com/beevik/etree"

	"github.com/inode64/virtkeep/internal/manifest"
)

var errDefinition = errors.New("unexpected definition of the machine")

// layout says where the parts of a restored machine are.
type layout struct {
	// directory is absolute.
	directory string
	format    string
	// name is the new name, or empty to restore the machine with its identity.
	name string
	// disks are the names of the restored ones.
	disks []string
	// firmware and tpm tell if the backup has them.
	firmware    bool
	tpm         bool
	implicitTPM bool
}

// relocate rewrites a definition for the restored files. It also returns what the new machine does not have. Nothing
// in the result refers to the disks of the original machine, because both could write to them at the same time.
func (l *layout) relocate(definition string) (string, []string, error) {
	document := etree.NewDocument()

	err := document.ReadFromString(definition)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", errDefinition, err)
	}

	root := document.SelectElement("domain")
	if root == nil || root.SelectElement("devices") == nil {
		return "", nil, fmt.Errorf("%w: it has no devices", errDefinition)
	}

	// The definition was taken from a running machine, which may have been started only for the backup.
	root.RemoveAttr("id")

	if metadata := root.SelectElement("metadata"); metadata != nil {
		removeAll(metadata, "virtkeep:idle")
	}

	missing, err := l.moveDisks(root.SelectElement("devices"))
	if err != nil {
		return "", nil, err
	}

	missing = append(missing, removeStorage(root.SelectElement("devices"))...)
	missing = append(missing, l.moveState(root)...)
	missing = append(missing, hostParts(root)...)

	// It tells the system of the machine that it went back in time, so it must be new.
	if generation := root.SelectElement("genid"); generation != nil {
		generation.SetText(uuid.New().String())
	}

	if l.name != "" {
		l.rename(root)
	}

	text, err := document.WriteToString()
	if err != nil {
		return "", nil, fmt.Errorf("write the definition: %w", err)
	}

	return text, missing, nil
}

func (l *layout) moveDisks(devices *etree.Element) ([]string, error) {
	var missing []string

	found := make(map[string]bool, len(l.disks))

	for _, disk := range devices.SelectElements("disk") {
		name := ""
		if target := disk.SelectElement("target"); target != nil {
			name = target.SelectAttrValue("dev", "")
		}

		removeAll(disk, "backingStore", "mirror")

		switch kind := disk.SelectAttrValue("device", "disk"); {
		case slices.Contains(l.disks, name):
			if found[name] {
				return nil, fmt.Errorf("%w: repeated disk %q", errDefinition, name)
			}

			found[name] = true
			l.moveDisk(disk, name)
		case kind == "cdrom" || kind == "floppy":
			// The drive stays, without the medium.
			if removeAll(disk, "source") {
				missing = append(missing, "the medium of "+name)
			}
		default:
			devices.RemoveChild(disk)

			missing = append(missing, "the disk "+name+", which is not in the backup")
		}
	}

	if len(found) != len(l.disks) {
		return nil, fmt.Errorf("%w: it has %d of the %d disks", errDefinition, len(found), len(l.disks))
	}

	return missing, nil
}

// removeStorage removes what is stored outside the disks. The backup does not have it.
func removeStorage(devices *etree.Element) []string {
	var missing []string

	for _, device := range devices.ChildElements() {
		kind := device.SelectAttrValue("type", "")

		switch {
		case device.Tag == "hostdev" && (kind == "scsi" || kind == "scsi_host"):
			missing = append(missing, "a SCSI device of the host")
		case device.Tag == "memory" && device.FindElement("source/path") != nil:
			missing = append(missing, "the memory stored in "+device.FindElement("source/path").Text())
		case device.Tag == "pstore":
			missing = append(missing, "the failure log of the system")
		default:
			continue
		}

		devices.RemoveChild(device)
	}

	return missing
}

func (l *layout) moveDisk(disk *etree.Element, name string) {
	// The export of QEMU was already decrypted, and the credentials were for the old place.
	removeAll(disk, "source", "auth", "encryption")

	source := etree.NewElement("source")
	source.CreateAttr("file", filepath.Join(l.directory, name+"."+l.format))
	disk.AddChild(source)
	disk.CreateAttr("type", "file")

	driver := disk.SelectElement("driver")
	if driver == nil {
		driver = disk.CreateElement("driver")
		driver.CreateAttr("name", "qemu")
	}

	driver.CreateAttr("type", l.format)

	if l.format != FormatQCOW2 {
		// Libvirt rejects them for any other format.
		driver.RemoveAttr("discard_no_unref")
		removeAll(driver, "metadata_cache")
	}
}

// moveState points the machine to the restored UEFI variables and TPM. Without them, libvirt creates new ones: the
// machine must never use the ones of the original.
func (l *layout) moveState(root *etree.Element) []string {
	var missing []string

	variables, store := root.FindElement("os/nvram"), root.FindElement("os/varstore")
	if (variables != nil || store != nil) && !l.firmware {
		missing = append(missing, "the UEFI variables")
	}

	firmware := ""
	if l.firmware {
		firmware = filepath.Join(l.directory, manifest.FirmwareFile)
	}

	if variables != nil {
		// The path is either the text or the source, depending on the type.
		variables.RemoveAttr("type")
		removeAll(variables, "source")
		variables.SetText(firmware)
	}

	if store != nil {
		store.RemoveAttr("path")

		if firmware != "" {
			store.CreateAttr("path", firmware)
		}
	}

	backend := root.FindElement("devices/tpm/backend[@type='emulator']")
	if backend == nil {
		return missing
	}

	if !l.tpm {
		missing = append(missing, "the state of the TPM")

		removeAll(backend, "source")
	}

	// Without a source, libvirt chooses the place from the UUID.
	if source := backend.SelectElement("source"); source != nil {
		location := filepath.Join(l.directory, manifest.TPMDirectory)
		if source.SelectAttrValue("type", "") == "file" {
			location = filepath.Join(location, filepath.Base(source.SelectAttrValue("path", "")))
		}

		source.CreateAttr("path", location)
	} else {
		l.implicitTPM = l.tpm
	}

	return missing
}

// hostParts returns what the definition still takes from the original host, because nothing in the backup replaces it.
func hostParts(root *etree.Element) []string {
	var missing []string

	for _, name := range []string{"kernel", "initrd", "dtb"} {
		if file := root.FindElement("os/" + name); file != nil {
			missing = append(missing, "the boot file "+file.Text()+", which the definition still uses")
		}
	}

	if root.FindElement("devices/tpm/backend[@type='emulator']/encryption") != nil {
		missing = append(missing, "the libvirt secret that encrypts the TPM, which the definition still uses")
	}

	return missing
}

// rename gives the machine an identity of its own, so that it can exist next to the original one.
func (l *layout) rename(root *etree.Element) {
	identifier := uuid.New().String()

	setText(root, "name", l.name)
	setText(root, "uuid", identifier)

	// The BIOS repeats the UUID, and libvirt rejects the definition if they are different.
	if entry := root.FindElement("sysinfo/system/entry[@name='uuid']"); entry != nil {
		entry.SetText(identifier)
	}

	for _, address := range root.FindElements("devices/interface/mac") {
		address.CreateAttr("address", randomMAC())
	}

	for _, socket := range root.FindElements("devices/vsock/cid") {
		socket.CreateAttr("auto", "yes")
		socket.RemoveAttr("address")
	}
}

func setText(parent *etree.Element, name, text string) {
	element := parent.SelectElement(name)
	if element == nil {
		element = parent.CreateElement(name)
	}

	element.SetText(text)
}

func removeAll(parent *etree.Element, names ...string) bool {
	removed := false

	for _, name := range names {
		for _, element := range parent.SelectElements(name) {
			parent.RemoveChild(element)

			removed = true
		}
	}

	return removed
}

// randomMAC uses the prefix of QEMU. The last bytes of a UUID are random.
func randomMAC() string {
	random := uuid.New()

	return fmt.Sprintf("52:54:00:%02x:%02x:%02x", random[13], random[14], random[15])
}
