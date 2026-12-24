package hypervisor

import (
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var (
	errNoDisks     = errors.New("no disk can be backed up")
	errUnsupported = errors.New("only qcow2 disks are supported")
	errFirmware    = errors.New("unsupported storage for the UEFI variables")
	errOwner       = errors.New("cannot tell which user runs QEMU")
)

type domainXML struct {
	XMLName xml.Name `xml:"domain"`
	// ID is empty when the machine is off.
	ID       string          `xml:"id,attr"`
	NVRAM    nvramXML        `xml:"os>nvram"`
	VarStore varStoreXML     `xml:"os>varstore"`
	Disks    []domainDiskXML `xml:"devices>disk"`
	TPM      []tpmXML        `xml:"devices>tpm>backend"`
	Labels   []labelXML      `xml:"seclabel"`
	Host     []hostDeviceXML `xml:"devices>hostdev"`
	Shared   []sharedXML     `xml:"devices>filesystem"`
	Memory   []string        `xml:"devices>memory>source>path"`
	Pstore   []struct{}      `xml:"devices>pstore"`
}

// sharedXML is a directory of the host that the machine can use.
type sharedXML struct {
	Source struct {
		Directory string `xml:"dir,attr"`
	} `xml:"source"`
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
	Type   string    `xml:"type,attr"`
	Source sourceXML `xml:"source"`
}

type sourceXML struct {
	File string `xml:"file,attr"`
	Path string `xml:"path,attr"`
}

type labelXML struct {
	Model string `xml:"model,attr"`
	Label string `xml:"label"`
}

type domainDiskXML struct {
	ReadOnly *struct{}     `xml:"readonly"`
	Source   diskSourceXML `xml:"source"`
	Device   string        `xml:"device,attr"`
	Driver   driverXML     `xml:"driver"`
	Target   targetXML     `xml:"target"`
}

// diskSourceXML has a different attribute for each type of disk.
type diskSourceXML struct {
	File   string `xml:"file,attr"`
	Device string `xml:"dev,attr"`
	Name   string `xml:"name,attr"`
	Pool   string `xml:"pool,attr"`
	Volume string `xml:"volume,attr"`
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

// parse fills the parts of the domain that come from its live definition.
func (d *Domain) parse(tpmDirectory string, exclude []string) error {
	var definition domainXML

	err := decodeDomain(d.XML, &definition)
	if err != nil {
		return err
	}

	err = d.selectDisks(definition.Disks, exclude)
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
		// Libvirt chooses the user when the machine starts. A definition taken from a running one has an empty label.
		if label.Model != "dac" || definition.ID == "" {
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
func (d *Domain) selectDisks(devices []domainDiskXML, exclude []string) error {
	for _, disk := range devices {
		name := disk.Target.Name

		reason, err := disk.omission(exclude)
		if err != nil {
			return err
		}

		if reason == "" {
			d.Disks = append(d.Disks, name)
		} else {
			d.Omitted = append(d.Omitted, "the disk "+name+", because "+reason)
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
		d.Omitted = append(d.Omitted, "the shared directory "+shared.Source.Directory+", because it is not a disk")
	}

	for _, path := range definition.Memory {
		d.Omitted = append(d.Omitted, "the memory stored in "+path+", because it is not a disk")
	}

	if len(definition.Pstore) != 0 {
		d.Omitted = append(d.Omitted, "the failure log of the system, because it is not a disk")
	}
}

// omission returns why a disk is left out of the backups, or an error if that would not be right.
func (d domainDiskXML) omission(exclude []string) (string, error) {
	switch {
	case d.ReadOnly != nil:
		return "the machine cannot write to it", nil
	case d.Device == "cdrom" || d.Device == "floppy":
		return "its medium is removable", nil
	case slices.Contains(exclude, d.Target.Name):
		return "the configuration excludes it", nil
	case d.Driver.Type != "qcow2":
		return "", fmt.Errorf("%w: %s is %q", errUnsupported, d.Target.Name, d.Driver.Type)
	default:
		return "", nil
	}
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

func parseBackupSocket(description string) (string, error) {
	var backup domainBackupXML

	err := xml.Unmarshal([]byte(description), &backup)
	if err != nil {
		return "", fmt.Errorf("decode the running backup: %w", err)
	}

	return backup.Server.Socket, nil
}

// BitmapName returns the name under which a disk exports its dirty bitmap.
func BitmapName(disk string) string {
	return "virtkeep-" + disk
}

func backupXML(disks []string, request BackupRequest) (string, string, error) {
	backup := domainBackupXML{
		XMLName:     xml.Name{Space: "", Local: "domainbackup"},
		Mode:        "pull",
		Incremental: request.Incremental,
		Server:      serverXML{Transport: "unix", Socket: request.Socket},
		Disks:       make([]backupDiskXML, 0, len(disks)),
	}
	checkpoint := checkpointXML{
		XMLName: xml.Name{Space: "", Local: "domaincheckpoint"},
		Name:    request.Checkpoint,
		Disks:   make([]checkpointDiskXML, 0, len(disks)),
	}

	for _, disk := range disks {
		entry := backupDiskXML{
			Name: disk, Backup: "yes", Type: "file", ExportName: disk, ExportBitmap: "",
			Scratch: &scratchXML{File: filepath.Join(request.ScratchDirectory, disk+".qcow2")},
		}
		if request.Incremental != "" {
			entry.ExportBitmap = BitmapName(disk)
		}

		backup.Disks = append(backup.Disks, entry)
		checkpoint.Disks = append(checkpoint.Disks, checkpointDiskXML{Name: disk, Checkpoint: "bitmap"})
	}

	backupText, err := xml.Marshal(backup)
	if err != nil {
		return "", "", fmt.Errorf("encode the backup request: %w", err)
	}

	checkpointText, err := xml.Marshal(checkpoint)
	if err != nil {
		return "", "", fmt.Errorf("encode the checkpoint request: %w", err)
	}

	return string(backupText), string(checkpointText), nil
}
