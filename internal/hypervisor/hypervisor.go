// Package hypervisor controls the backups and checkpoints of the local libvirt daemon.
package hypervisor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/digitalocean/go-libvirt"
	"github.com/digitalocean/go-libvirt/socket/dialers"
)

// CheckpointPrefix marks the checkpoints that belong to virtkeep. Others are never modified.
const CheckpointPrefix = "virtkeep-"

const (
	endTimeout = 30 * time.Second
	endPoll    = 20 * time.Millisecond
)

var (
	// ErrInactive reports that libvirt cannot back up the domain because it is not running.
	ErrInactive = errors.New("the domain is not running")
	// ErrBrokenCheckpoint reports that the bitmaps of a checkpoint are missing or inconsistent.
	ErrBrokenCheckpoint = errors.New("the checkpoint cannot be used for an incremental backup")

	// ErrDisconnected reports that the connection to libvirt was lost.
	ErrDisconnected = errors.New("the connection to libvirt was lost")

	// ErrReplaced reports that the machine found by name is not the one locked for the backup.
	ErrReplaced = errors.New("the name belongs to another machine now")

	// ErrExists reports that a new domain would replace another one.
	ErrExists = errors.New("a domain with the same name or UUID already exists")

	errForeignCheckpoint = errors.New("the checkpoint does not belong to virtkeep")
	errStillRunning      = errors.New("the backup job did not end in time")
)

// Client is a connection to libvirt.
type Client struct {
	connection   *libvirt.Libvirt
	uri          libvirt.ConnectURI
	tpmDirectory string
}

// Owner is a user of the host.
type Owner struct {
	UID int
	GID int
}

// DiskSelection uses the target names in the domain definition. Exclude takes precedence over Include.
type DiskSelection struct {
	Include []string
	Exclude []string
}

// Domain is a virtual machine.
type Domain struct {
	// Images identifies the local files of each disk with a bitmap. An empty value cannot prove continuity.
	Images map[string]string
	Name   string
	XML    string
	// Firmware is the file with the UEFI variables, if there is one.
	Firmware string
	// TPM is the file or the directory with the state of the emulated TPM, if there is one.
	TPM string
	// Owner is the user that runs QEMU. It is nil when it is the same one that runs libvirt.
	Owner *Owner
	// AppArmor is the profile that libvirt wrote to confine QEMU, if there is one.
	AppArmor string
	// Disks are the targets of the disks to back up.
	Disks []string
	// Whole are the ones among them that every backup reads whole, because their modified blocks cannot be recorded.
	Whole []string
	// Omitted describes the parts of the machine that are not backed up.
	Omitted []string

	handle libvirt.Domain
	UUID   uuid.UUID
}

// CheckUUID guards against a name being reused between the lock and a later lookup.
func (d *Domain) CheckUUID(locked string) error {
	if d.UUID.String() != locked {
		return fmt.Errorf("%w: %s", ErrReplaced, d.Name)
	}

	return nil
}

// Records reports whether the modified blocks of a disk are recorded.
func (d *Domain) Records(disk string) bool { return !slices.Contains(d.Whole, disk) }

// Checkpointed reports whether the machine can have checkpoints, for which one disk with a record is enough.
func (d *Domain) Checkpointed() bool { return len(d.Whole) < len(d.Disks) }

// BackupRequest describes a pull backup of a domain.
type BackupRequest struct {
	// Socket is where QEMU will export the disks.
	Socket string
	// ScratchDirectory receives the old content of the blocks written during the backup.
	ScratchDirectory string
	// Checkpoint is created at the same instant as the backup. It is empty if the domain cannot have checkpoints.
	Checkpoint string
	// Incremental is the checkpoint to compare with. It is empty for a full backup.
	Incremental string
}

// Connect opens a connection through the socket of the libvirt daemon. The TPM directory is where libvirt keeps the
// state of the emulated TPMs whose definition does not name another place.
func Connect(socket, uri, tpmDirectory string) (*Client, error) {
	client := &Client{
		connection: libvirt.NewWithDialer(dialers.NewLocal(dialers.WithSocket(socket))),
		uri:        libvirt.ConnectURI(uri), tpmDirectory: tpmDirectory,
	}

	err := client.connection.ConnectToURI(client.uri)
	if err != nil {
		return nil, fmt.Errorf("connect to libvirt at %s: %w", socket, err)
	}

	return client, nil
}

// Reconnect opens the connection again if it was lost. The other calls never do it on their own: when the daemon stops
// during a backup, nobody knows what it did last.
func (c *Client) Reconnect(ctx context.Context) error {
	err := c.ready(ctx)
	if !errors.Is(err, ErrDisconnected) {
		return err
	}

	err = c.connection.ConnectToURI(c.uri)
	if err != nil {
		return fmt.Errorf("connect to libvirt again: %w", err)
	}

	return nil
}

// Close closes the connection.
func (c *Client) Close() error {
	err := c.connection.Disconnect()
	if err != nil {
		return fmt.Errorf("disconnect from libvirt: %w", err)
	}

	return nil
}

// Versions returns the versions of libvirt and QEMU.
func (c *Client) Versions(ctx context.Context) (string, string, error) {
	err := c.ready(ctx)
	if err != nil {
		return "", "", err
	}

	library, err := c.connection.ConnectGetLibVersion()
	if err != nil {
		return "", "", fmt.Errorf("get the libvirt version: %w", err)
	}

	emulator, err := c.connection.ConnectGetVersion()
	if err != nil {
		return "", "", fmt.Errorf("get the QEMU version: %w", err)
	}

	return formatVersion(library), formatVersion(emulator), nil
}

// UUID identifies a domain even while it is off, without reading its definition or opening its disks.
func (c *Client) UUID(ctx context.Context, name string) (string, error) {
	handle, err := c.find(ctx, name)
	if err != nil {
		return "", err
	}

	return uuid.UUID(handle.UUID).String(), nil
}

// Domain returns a running domain with the selected disks.
func (c *Client) Domain(ctx context.Context, name string, selection DiskSelection) (Domain, error) {
	handle, err := c.find(ctx, name)
	if err != nil {
		return Domain{}, err
	}

	active, err := c.connection.DomainIsActive(handle)
	if err != nil {
		return Domain{}, fmt.Errorf("get the state of the domain %q: %w", name, err)
	}

	if active == 0 {
		return Domain{}, fmt.Errorf("%w: %s", ErrInactive, name)
	}

	return c.describe(ctx, handle, selection)
}

// BeginBackup starts a backup and creates its checkpoint in one operation.
func (c *Client) BeginBackup(ctx context.Context, domain Domain, request BackupRequest) error {
	err := c.ready(ctx)
	if err != nil {
		return err
	}

	backup, checkpoint, err := backupXML(domain, request)
	if err != nil {
		return err
	}

	var optional libvirt.OptString
	if checkpoint != "" {
		optional = libvirt.OptString{checkpoint}
	}

	err = c.connection.DomainBackupBegin(domain.handle, backup, optional, 0)
	if hasCode(err, libvirt.ErrCheckpointInconsistent) {
		return fmt.Errorf("%w: %w", ErrBrokenCheckpoint, err)
	}

	if err != nil {
		return fmt.Errorf("begin the backup of %s: %w", domain.Name, err)
	}

	return nil
}

// ActiveBackup returns the socket of the running backup, or an empty string if there is none. The backup of another
// program can have no socket, and then it returns noSocket.
func (c *Client) ActiveBackup(ctx context.Context, domain Domain) (string, error) {
	err := c.ready(ctx)
	if err != nil {
		return "", err
	}

	description, err := c.connection.DomainBackupGetXMLDesc(domain.handle, 0)
	if hasCode(err, libvirt.ErrNoDomainBackup) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("get the running backup of %s: %w", domain.Name, err)
	}

	return parseBackupSocket(description)
}

// Busy reports whether a long operation is running on the domain. It can be a backup that is still starting, which
// ActiveBackup does not see.
func (c *Client) Busy(ctx context.Context, domain Domain) (bool, error) {
	err := c.ready(ctx)
	if err != nil {
		return false, err
	}

	kind, _, _, _, _, _, _, _, _, _, _, _, err := c.connection.DomainGetJobInfo(domain.handle) //nolint:dogsled // API.
	if hasCode(err, libvirt.ErrInternalError) {
		// This is the answer while the backup is starting: "backup job data missing".
		return true, nil
	}

	if err != nil {
		return false, fmt.Errorf("get the running operation of %s: %w", domain.Name, err)
	}

	return libvirt.DomainJobType(kind) != libvirt.DomainJobNone, nil
}

// EndBackup stops the export in that socket and removes the scratch files. The checkpoint is kept, and so is the backup
// of another program, which can begin as soon as this one ends.
func (c *Client) EndBackup(ctx context.Context, domain Domain, socket string) error {
	active, err := c.ActiveBackup(ctx, domain)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeoutCause(ctx, endTimeout, errStillRunning)
	defer cancel()

	// Libvirt answers before QEMU has closed the export, and until then the domain rejects another backup. The order is
	// repeated because a killed run can have left another job waiting for its turn, which begins as soon as this one
	// ends and looks the same. The order fails when the job has just ended on its own.
	for active == socket {
		abortErr := c.connection.DomainAbortJob(domain.handle)

		select {
		case <-ctx.Done():
			return errors.Join(fmt.Errorf("end the backup of %s: %w", domain.Name, context.Cause(ctx)), abortErr)
		case <-time.After(endPoll):
		}

		active, err = c.ActiveBackup(ctx, domain)
		if err != nil {
			return fmt.Errorf("check the end of the backup: %w", err)
		}
	}

	return nil
}

// Checkpoints returns our checkpoints in topological order and whether they form a single chain.
func (c *Client) Checkpoints(ctx context.Context, domain Domain) ([]string, bool, error) {
	err := c.ready(ctx)
	if err != nil {
		return nil, false, err
	}

	flags := uint32(libvirt.DomainCheckpointListTopological)

	checkpoints, _, err := c.connection.DomainListAllCheckpoints(domain.handle, 1, flags)
	if err != nil {
		return nil, false, fmt.Errorf("list the checkpoints of %s: %w", domain.Name, err)
	}

	names := make([]string, 0, len(checkpoints))
	linked := true

	for _, checkpoint := range checkpoints {
		if !strings.HasPrefix(checkpoint.Name, CheckpointPrefix) {
			continue
		}

		// libvirt can lose a parent link after a failed deletion. Wall time cannot prove ancestry.
		if linked && len(names) != 0 {
			info, err := c.checkpointInfo(checkpoint, 0)
			if err != nil {
				return nil, false, err
			}

			linked = info.Parent == names[len(names)-1]
		}

		names = append(names, checkpoint.Name)
	}

	return names, linked, nil
}

// DeleteCheckpoint removes a checkpoint; libvirt merges its changes into the previous one.
func (c *Client) DeleteCheckpoint(ctx context.Context, domain Domain, name string) error {
	return c.removeCheckpoint(ctx, domain, name, 0)
}

// DiscardCheckpoint may remove only the metadata. It is safe only when no older checkpoint will be continued.
// DeleteCheckpoint must be used instead when the changes need to reach a parent.
func (c *Client) DiscardCheckpoint(ctx context.Context, domain Domain, name string) error {
	err := c.removeCheckpoint(ctx, domain, name, 0)
	if err == nil {
		return nil
	}

	metadataErr := c.removeCheckpoint(ctx, domain, name, libvirt.DomainCheckpointDeleteMetadataOnly)
	if metadataErr != nil {
		return errors.Join(err, metadataErr)
	}

	return nil
}

// RetireCheckpoint removes a replaced checkpoint whose bitmap has not been tested by an incremental.
// With a missing bitmap libvirt can reparent children even when deletion fails, splitting the chain.
func (c *Client) RetireCheckpoint(ctx context.Context, domain Domain, name string) error {
	err := c.ready(ctx)
	if err != nil {
		return err
	}

	checkpoint := libvirt.DomainCheckpoint{Name: name, Dom: domain.handle}

	info, err := c.checkpointInfo(checkpoint, uint32(libvirt.DomainCheckpointXMLSize))
	if err != nil {
		return err
	}

	if info.Parent == "" {
		return c.DiscardCheckpoint(ctx, domain, name)
	}

	if !info.hasBitmaps() {
		return fmt.Errorf("defer the merge of %s until it has no parent: %w", name, ErrBrokenCheckpoint)
	}

	return c.DeleteCheckpoint(ctx, domain, name)
}

func (c *Client) checkpointInfo(
	checkpoint libvirt.DomainCheckpoint,
	flags uint32,
) (checkpointInfo, error) {
	description, err := c.connection.DomainCheckpointGetXMLDesc(
		checkpoint,
		uint32(libvirt.DomainCheckpointXMLNoDomain)|flags,
	)
	if err != nil {
		return checkpointInfo{}, fmt.Errorf("get the description of %s: %w", checkpoint.Name, err)
	}

	return parseCheckpoint(description)
}

func (c *Client) removeCheckpoint(
	ctx context.Context, domain Domain, name string, flags libvirt.DomainCheckpointDeleteFlags,
) error {
	if !strings.HasPrefix(name, CheckpointPrefix) {
		return fmt.Errorf("%w: %s", errForeignCheckpoint, name)
	}

	err := c.ready(ctx)
	if err != nil {
		return err
	}

	err = c.connection.DomainCheckpointDelete(libvirt.DomainCheckpoint{Name: name, Dom: domain.handle}, flags)
	if err != nil {
		return fmt.Errorf("delete the checkpoint %s of %s: %w", name, domain.Name, err)
	}

	return nil
}

func (c *Client) find(ctx context.Context, name string) (libvirt.Domain, error) {
	err := c.ready(ctx)
	if err != nil {
		return libvirt.Domain{}, err
	}

	handle, err := c.connection.DomainLookupByName(name)
	if err != nil {
		return libvirt.Domain{}, fmt.Errorf("find the domain %q: %w", name, err)
	}

	return handle, nil
}

func (c *Client) describe(ctx context.Context, handle libvirt.Domain, selection DiskSelection) (Domain, error) {
	domain := Domain{
		Name:     handle.Name,
		XML:      "",
		Firmware: "",
		TPM:      "",
		Owner:    nil,
		AppArmor: "",
		Images:   nil,
		Disks:    nil,
		Whole:    nil,
		Omitted:  nil,
		handle:   handle,
		UUID:     uuid.UUID(handle.UUID),
	}

	var err error

	domain.XML, err = c.connection.DomainGetXMLDesc(handle, libvirt.DomainXMLSecure)
	if err != nil {
		return domain, fmt.Errorf("get the definition of the domain %q: %w", domain.Name, err)
	}

	err = domain.parse(c.tpmDirectory, selection, c.volumeResolver(ctx))
	if err != nil {
		return domain, fmt.Errorf("domain %q: %w", domain.Name, err)
	}

	return domain, nil
}

// ready stops before the next call when the context has ended, because go-libvirt calls cannot be interrupted, or when
// the daemon has gone, which go-libvirt reports as an invalid argument.
func (c *Client) ready(ctx context.Context) error {
	err := context.Cause(ctx)
	if err != nil {
		return fmt.Errorf("libvirt call not started: %w", err)
	}

	if !c.connection.IsConnected() {
		return ErrDisconnected
	}

	return nil
}

func hasCode(err error, code libvirt.ErrorNumber) bool {
	failure, found := errors.AsType[libvirt.Error](err)

	return found && int64(failure.Code) == int64(code)
}

func formatVersion(version uint64) string {
	const (
		major = 1_000_000
		minor = 1_000
	)

	return fmt.Sprintf("%d.%d.%d", version/major, version%major/minor, version%minor)
}
