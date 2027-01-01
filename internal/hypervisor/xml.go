package hypervisor

import (
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var (
	errMissingDisk = errors.New("the requested disk is missing or cannot be backed up")
	errNoDisks     = errors.New("no disk can be backed up")
	errUnsupported = errors.New("the disk cannot be copied as it was at one instant")
	errFirmware    = errors.New("unsupported storage for the UEFI variables")
	errOwner       = errors.New("cannot tell which user runs QEMU")
)

// noSocket is not a path, so it is never the socket of virtkeep.
const noSocket = "none"

// oldQCOW2 is how an image of the version 2 of the format begins.
const oldQCOW2 = "QFI\xfb\x00\x00\x00\x02"

type domainXML struct {
	XMLName xml.Name `xml:"domain"`
	// ID is empty when the machine is off.
	ID          string          `xml:"id,attr"`
	Title       string          `xml:"title"`
	Description string          `xml:"description"`
	Metadata    metadataXML     `xml:"metadata"`
	NVRAM       nvramXML        `xml:"os>nvram"`
	VarStore    varStoreXML     `xml:"os>varstore"`
	Kernel      string          `xml:"os>kernel"`
	Initrd      string          `xml:"os>initrd"`
	DTB         string          `xml:"os>dtb"`
	Disks       []domainDiskXML `xml:"devices>disk"`
	TPM         []tpmXML        `xml:"devices>tpm>backend"`
	Labels      []labelXML      `xml:"seclabel"`
	Host        []hostDeviceXML `xml:"devices>hostdev"`
	Shared      []sharedXML     `xml:"devices>filesystem"`
	Memory      []string        `xml:"devices>memory>source>path"`
	Pstore      []struct{}      `xml:"devices>pstore"`
}

type metadataXML struct {
	Tags []metadataTagsXML `xml:"https://github.com/inode64/virtkeep tags"`
}

type metadataTagsXML struct {
	Values []string `xml:"tag"`
}

// sharedXML is a directory of the host that the machine can use.
type sharedXML struct {
	Source struct {
		Directory string `xml:"dir,attr"`
	} `xml:"source"`
	Target struct {
		Tag string `xml:"dir,attr"`
	} `xml:"target"`
}

type hostDeviceXML struct {
	Type string `xml:"type,attr"`
}

type nvramXML struct {
	Path   string    `xml:",chardata"`
	Type   string    `xml:"type,attr"`
	Source sourceXML `xml:"source"`
}

type varStoreXML struct {
	Path string `xml:"path,attr"`
}

type tpmXML struct {
	Encryption *struct{} `xml:"encryption"`
	Type       string    `xml:"type,attr"`
	Source     sourceXML `xml:"source"`
}

type sourceXML struct {
	File string `xml:"file,attr"`
	Path string `xml:"path,attr"`
}

type labelXML struct {
	Type  string `xml:"type,attr"`
	Model string `xml:"model,attr"`
	Label string `xml:"label"`
}

type backingXML struct {
	Backing *backingXML   `xml:"backingStore"`
	Source  diskSourceXML `xml:"source"`
	Format  driverXML     `xml:"format"`
}

type domainDiskXML struct {
	Backing   *backingXML   `xml:"backingStore"`
	ReadOnly  *struct{}     `xml:"readonly"`
	Shareable *struct{}     `xml:"shareable"`
	Source    diskSourceXML `xml:"source"`
	Type      string        `xml:"type,attr"`
	Device    string        `xml:"device,attr"`
	Driver    driverXML     `xml:"driver"`
	Target    targetXML     `xml:"target"`
}

// diskSourceXML has a different attribute for each type of disk.
type diskSourceXML struct {
	ExternalData *struct{} `xml:"dataStore"`
	Slices       *struct{} `xml:"slices"`
	File         string    `xml:"file,attr"`
	Device       string    `xml:"dev,attr"`
	Name         string    `xml:"name,attr"`
	Pool         string    `xml:"pool,attr"`
	Volume       string    `xml:"volume,attr"`
}

func (s diskSourceXML) String() string {
	if s.Pool != "" {
		return s.Pool + "/" + s.Volume
	}

	return cmp.Or(s.File, s.Device, s.Name)
}

type driverXML struct {
	Type string `xml:"type,attr"`
}

type targetXML struct {
	Name string `xml:"dev,attr"`
}

type domainBackupXML struct {
	XMLName     xml.Name        `xml:"domainbackup"`
	Mode        string          `xml:"mode,attr"`
	Incremental string          `xml:"incremental,omitempty"`
	Server      serverXML       `xml:"server"`
	Disks       []backupDiskXML `xml:"disks>disk"`
}

type serverXML struct {
	Transport string `xml:"transport,attr"`
	Socket    string `xml:"socket,attr"`
}

type backupDiskXML struct {
	Scratch      *scratchXML `xml:"scratch"`
	Name         string      `xml:"name,attr"`
	Backup       string      `xml:"backup,attr"`
	Mode         string      `xml:"backupmode,attr,omitempty"`
	Type         string      `xml:"type,attr,omitempty"`
	ExportName   string      `xml:"exportname,attr,omitempty"`
	ExportBitmap string      `xml:"exportbitmap,attr,omitempty"`
}

type scratchXML struct {
	File string `xml:"file,attr"`
}

type checkpointXML struct {
	XMLName xml.Name            `xml:"domaincheckpoint"`
	Name    string              `xml:"name"`
	Disks   []checkpointDiskXML `xml:"disks>disk"`
}

type checkpointDiskXML struct {
	Name       string `xml:"name,attr"`
	Checkpoint string `xml:"checkpoint,attr"`
}

func decodeDomain(definition string, parts any) error {
	err := xml.Unmarshal([]byte(definition), parts)
	if err != nil {
		return fmt.Errorf("decode the domain definition: %w", err)
	}

	return nil
}

// extractTags reads discovery tags from virtkeep metadata (<tags><tag>...) and "virtkeep:<tag>" tokens in title or
// description.
func extractTags(definition domainXML) []string {
	var tags []string

	for _, group := range definition.Metadata.Tags {
		for _, value := range group.Values {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				tags = append(tags, trimmed)
			}
		}
	}

	const prefix = markPrefix + ":"

	for _, text := range [...]string{definition.Title, definition.Description} {
		for word := range strings.FieldsSeq(text) {
			tag, found := strings.CutPrefix(word, prefix)
			if !found {
				continue
			}

			tag = strings.TrimRight(tag, ",.;:")
			if tag != "" {
				tags = append(tags, tag)
			}
		}
	}

	slices.Sort(tags)

	return slices.Compact(tags)
}

// parse fills the parts of the domain that come from its live definition.
func (d *Domain) parse(tpmDirectory string, selection DiskSelection, resolve func(diskSourceXML) string) error {
	var definition domainXML

	err := decodeDomain(d.XML, &definition)
	if err != nil {
		return err
	}

	err = d.selectDisks(definition.Disks, selection, resolve)
	if err != nil {
		return err
	}

	d.omitStorage(definition)

	d.Firmware, err = selectFirmware(definition)
	if err != nil {
		return err
	}

	for _, tpm := range definition.TPM {
		switch {
		case tpm.Type != "emulator":
			d.Omitted = append(d.Omitted, "the state of the TPM, because it is not emulated by libvirt")
		case tpm.Source.Path != "":
			d.TPM = tpm.Source.Path
		default:
			d.TPM = filepath.Join(tpmDirectory, d.UUID.String())
		}
	}

	for _, label := range definition.Labels {
		// The administrator writes the profile of a static label, and nobody knows where it is.
		if label.Model == "apparmor" && label.Type == "dynamic" {
			d.AppArmor = label.Label
		}

		// Libvirt chooses the user when the machine starts. A definition taken from a running one has an empty label.
		if label.Model != "dac" || definition.ID == "" || label.Type == "none" {
			continue
		}

		d.Owner, err = parseOwner(label.Label)
		if err != nil {
			return err
		}
	}

	return nil
}

// selectDisks finds the disks to back up. A writable disk that cannot be backed up is an error unless it is excluded,
// because skipping it would produce an incomplete copy that looks complete.
func (d *Domain) selectDisks(
	devices []domainDiskXML,
	selection DiskSelection,
	resolve func(diskSourceXML) string,
) error {
	d.Images = make(map[string]string)

	for _, disk := range devices {
		name := disk.Target.Name

		if reason := disk.omission(selection); reason != "" {
			d.Omitted = append(d.Omitted, "the disk "+name+", because "+reason)

			continue
		}

		if obstacle := disk.obstacle(); obstacle != "" {
			return fmt.Errorf("%w: %s, because %s", errUnsupported, name, obstacle)
		}

		d.Disks = append(d.Disks, name)

		disk = disk.resolved(resolve)
		if disk.recordable() {
			d.Images[name] = disk.identity()
		} else {
			d.Whole = append(d.Whole, name)
		}
	}

	// A missing target must not turn a requested backup into a partial one that looks complete.
	for _, name := range selection.Include {
		if !slices.Contains(selection.Exclude, name) && !slices.Contains(d.Disks, name) {
			return fmt.Errorf("%w: %s", errMissingDisk, name)
		}
	}

	if len(d.Disks) == 0 {
		return errNoDisks
	}

	return nil
}

// omitStorage notes what the machine stores outside its disks, because libvirt cannot back it up.
func (d *Domain) omitStorage(definition domainXML) {
	for _, device := range definition.Host {
		if device.Type == "scsi" || device.Type == "scsi_host" {
			d.Omitted = append(d.Omitted, "a SCSI device of the host, because it is not a disk of libvirt")
		}
	}

	for _, shared := range definition.Shared {
		description := "a shared directory"

		switch {
		case shared.Source.Directory != "":
			description = "the shared directory " + shared.Source.Directory
		case shared.Target.Tag != "":
			// With an external virtiofsd, libvirt knows the socket and the mount tag but not the host directory.
			description = "the shared directory tagged " + strconv.Quote(shared.Target.Tag)
		}

		d.Omitted = append(d.Omitted, description+", because it is not a disk")
	}

	for _, path := range definition.Memory {
		d.Omitted = append(d.Omitted, "the memory stored in "+path+", because it is not a disk")
	}

	for _, path := range []string{definition.Kernel, definition.Initrd, definition.DTB} {
		if path != "" {
			d.Omitted = append(d.Omitted, "the boot file "+path+", because it is not a disk")
		}
	}

	for _, tpm := range definition.TPM {
		if tpm.Encryption != nil {
			d.Omitted = append(d.Omitted, "the secret that encrypts the TPM, because only libvirt has it")
		}
	}

	if len(definition.Pstore) != 0 {
		d.Omitted = append(d.Omitted, "the failure log of the system, because it is not a disk")
	}
}

// omission returns why a disk is left out of the backups, if that is right.
func (d domainDiskXML) omission(selection DiskSelection) string {
	switch {
	case d.ReadOnly != nil:
		return "the machine cannot write to it"
	case d.Device == "cdrom" || d.Device == "floppy":
		return "its medium is removable"
	case slices.Contains(selection.Exclude, d.Target.Name):
		return "the configuration excludes it"
	case selection.Include != nil && !slices.Contains(selection.Include, d.Target.Name):
		return "the configuration does not include it"
	default:
		return ""
	}
}

// obstacle returns why a copy of the disk could mix two instants. QEMU only keeps the old content of the blocks that it
// writes itself, and libvirt does not reject these disks.
func (d domainDiskXML) obstacle() string {
	switch {
	case d.Device == "lun":
		return "the machine sends its own orders to the device"
	case d.Type == "vhostuser":
		return "another program writes to it"
	case d.Shareable != nil:
		return "other machines can write to it"
	default:
		return ""
	}
}

// The header and the identity must refer to the same image, including a file in a storage pool.
func (d domainDiskXML) resolved(resolve func(diskSourceXML) string) domainDiskXML {
	if d.Type == "volume" && d.Driver.Type == "qcow2" && resolve != nil {
		d.Source.File = resolve(d.Source)
	}

	return d
}

// recordable reports whether QEMU can store in the image the record of its modified blocks.
func (d domainDiskXML) recordable() bool {
	return d.Driver.Type == "qcow2" && !d.Source.isOldQCOW2()
}

// isOldQCOW2 recognizes the version 2 of the format, which has no place for the record. The definition does not tell
// which one it is. When the image cannot be read from here, libvirt rejects the backup if it is an old one.
func (s diskSourceXML) isOldQCOW2() bool {
	image, err := os.Open(cmp.Or(s.File, s.Device))
	if err != nil {
		return false
	}

	header := make([]byte, len(oldQCOW2))
	_, err = io.ReadFull(image, header)

	return errors.Join(err, image.Close()) == nil && string(header) == oldQCOW2
}

func selectFirmware(definition domainXML) (string, error) {
	if definition.NVRAM.Type != "" && definition.NVRAM.Type != "file" {
		return "", fmt.Errorf("%w: %q", errFirmware, definition.NVRAM.Type)
	}

	return cmp.Or(
		definition.NVRAM.Source.File, strings.TrimSpace(definition.NVRAM.Path), definition.VarStore.Path,
	), nil
}

// parseOwner reads a label such as "+77:+77", where the sign means that the name is a number.
func parseOwner(label string) (*Owner, error) {
	userName, groupName, found := strings.Cut(label, ":")
	if !found {
		return nil, fmt.Errorf("%w: %q", errOwner, label)
	}

	uid, userErr := parseID(userName, func() (string, error) {
		account, err := user.Lookup(userName)
		if err != nil {
			return "", fmt.Errorf("find the user: %w", err)
		}

		return account.Uid, nil
	})
	gid, groupErr := parseID(groupName, func() (string, error) {
		group, err := user.LookupGroup(groupName)
		if err != nil {
			return "", fmt.Errorf("find the group: %w", err)
		}

		return group.Gid, nil
	})

	err := errors.Join(userErr, groupErr)
	if err != nil {
		return nil, fmt.Errorf("%w: %q: %w", errOwner, label, err)
	}

	return &Owner{UID: uid, GID: gid}, nil
}

// parseID reads a number, or finds it when the text is a name.
func parseID(text string, find func() (string, error)) (int, error) {
	number, err := strconv.Atoi(strings.TrimPrefix(text, "+"))
	if err == nil {
		return number, nil
	}

	found, err := find()
	if err != nil {
		return 0, err
	}

	number, err = strconv.Atoi(found)
	if err != nil {
		return 0, fmt.Errorf("read the number: %w", err)
	}

	return number, nil
}

// parseBackupSocket returns noSocket for the backups that write to a file or listen in the network. Another program
// began them.
func parseBackupSocket(description string) (string, error) {
	var backup domainBackupXML

	err := xml.Unmarshal([]byte(description), &backup)
	if err != nil {
		return "", fmt.Errorf("decode the running backup: %w", err)
	}

	return cmp.Or(backup.Server.Socket, noSocket), nil
}

type checkpointInfo struct {
	XMLName xml.Name `xml:"domaincheckpoint"`
	Parent  string   `xml:"parent>name"`
	Disks   []struct {
		Size *uint64 `xml:"size,attr"`
		Mode string  `xml:"checkpoint,attr"`
	} `xml:"disks>disk"`
}

func parseCheckpoint(description string) (checkpointInfo, error) {
	var checkpoint checkpointInfo

	err := xml.Unmarshal([]byte(description), &checkpoint)
	if err != nil {
		return checkpointInfo{}, fmt.Errorf("decode the checkpoint: %w", err)
	}

	return checkpoint, nil
}

// A zero estimate is valid. An absent estimate means libvirt could not account for that bitmap.
func (info checkpointInfo) hasBitmaps() bool {
	found := false

	for _, disk := range info.Disks {
		if disk.Mode == "bitmap" {
			if disk.Size == nil {
				return false
			}

			found = true
		}
	}

	return found
}

// BitmapName returns the name under which a disk exports its dirty bitmap.
func BitmapName(disk string) string {
	return "virtkeep-" + disk
}

func backupXML(domain Domain, request BackupRequest) (string, string, error) {
	backup := domainBackupXML{
		XMLName:     xml.Name{Space: "", Local: "domainbackup"},
		Mode:        "pull",
		Incremental: request.Incremental,
		Server:      serverXML{Transport: "unix", Socket: request.Socket},
		Disks:       make([]backupDiskXML, 0, len(domain.Disks)),
	}
	checkpoint := checkpointXML{
		XMLName: xml.Name{Space: "", Local: "domaincheckpoint"},
		Name:    request.Checkpoint,
		Disks:   make([]checkpointDiskXML, 0, len(domain.Disks)),
	}

	for _, disk := range domain.Disks {
		entry := backupDiskXML{
			Name: disk, Backup: "yes", Mode: "", Type: "file", ExportName: disk, ExportBitmap: "",
			Scratch: &scratchXML{File: filepath.Join(request.ScratchDirectory, disk+".qcow2")},
		}

		switch {
		case request.Incremental == "":
		case domain.Records(disk):
			entry.ExportBitmap = BitmapName(disk)
		default:
			entry.Mode = "full"
		}

		backup.Disks = append(backup.Disks, entry)

		if domain.Records(disk) {
			checkpoint.Disks = append(checkpoint.Disks, checkpointDiskXML{Name: disk, Checkpoint: "bitmap"})
		}
	}

	backupText, err := xml.Marshal(backup)
	if err != nil {
		return "", "", fmt.Errorf("encode the backup request: %w", err)
	}

	if request.Checkpoint == "" {
		return string(backupText), "", nil
	}

	checkpointText, err := xml.Marshal(checkpoint)
	if err != nil {
		return "", "", fmt.Errorf("encode the checkpoint request: %w", err)
	}

	return string(backupText), string(checkpointText), nil
}
