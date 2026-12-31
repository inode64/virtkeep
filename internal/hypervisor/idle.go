package hypervisor

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"slices"

	"github.com/digitalocean/go-libvirt"
)

const (
	// The mark of the machines that StartIdle started. Libvirt forgets it when they stop.
	markPrefix = "virtkeep"
	markSpace  = "https://github.com/inode64/virtkeep"
	mark       = "<idle/>"
)

var (
	// ErrNotStartable reports that starting a machine only for its backup could do harm.
	ErrNotStartable = errors.New("the machine cannot be started only for its backup")

	errSuspended   = errors.New("its memory is saved on the disk, and would be lost")
	errHostDevices = errors.New("it uses devices of the host, which another machine may be using")
)

type hostDevicesXML struct {
	XMLName    xml.Name   `xml:"domain"`
	Devices    []struct{} `xml:"devices>hostdev"`
	Disks      []typedXML `xml:"devices>disk"`
	Interfaces []typedXML `xml:"devices>interface"`
}

type typedXML struct {
	Type string `xml:"type,attr"`
}

// Startable returns a machine that is off, if StartIdle can start it.
func (c *Client) Startable(ctx context.Context, name string, selection DiskSelection) (Domain, error) {
	handle, err := c.find(ctx, name)
	if err != nil {
		return Domain{}, err
	}

	saved, err := c.connection.DomainHasManagedSaveImage(handle, 0)
	if err != nil {
		return Domain{}, fmt.Errorf("look for the saved memory of the domain %q: %w", name, err)
	}

	// Libvirt would restore the memory and delete the file.
	if saved != 0 {
		return Domain{}, fmt.Errorf("%w: %w", ErrNotStartable, errSuspended)
	}

	domain, err := c.describe(ctx, handle, selection)
	if err != nil {
		return Domain{}, err
	}

	return domain, rejectHostDevices(domain.XML)
}

func rejectHostDevices(description string) error {
	var devices hostDevicesXML

	err := decodeDomain(description, &devices)
	if err != nil {
		return err
	}

	// Libvirt detaches both from the host: the disk is a PCI device, and not a file.
	if len(devices.Devices) != 0 || slices.Contains(devices.Interfaces, typedXML{Type: "hostdev"}) ||
		slices.Contains(devices.Disks, typedXML{Type: "nvme"}) {
		return fmt.Errorf("%w: %w", ErrNotStartable, errHostDevices)
	}

	return nil
}

// StartIdle starts a machine that is off, without running its processors, because libvirt only backs up the ones that
// are active. It is marked, so that StopIdle can recognize it later, also from another process.
func (c *Client) StartIdle(ctx context.Context, name, locked string, selection DiskSelection) (Domain, error) {
	domain, err := c.Startable(ctx, name, selection)
	if err != nil {
		return Domain{}, err
	}

	err = domain.CheckUUID(locked)
	if err != nil {
		return Domain{}, err
	}

	_, err = c.connection.DomainCreateWithFlags(domain.handle, uint32(libvirt.DomainStartPaused))
	if err != nil {
		return Domain{}, fmt.Errorf("start the domain %q in pause: %w", name, err)
	}

	err = c.setMark(domain, libvirt.OptString{mark})
	if err == nil {
		// Some parts, such as the user that runs QEMU, are only known now.
		domain, err = c.describe(ctx, domain.handle, selection)
	}

	if err != nil {
		return Domain{}, errors.Join(err, c.turnOff(domain))
	}

	return domain, nil
}

// Idle reports whether StartIdle started the machine and it has never run since then.
func (c *Client) Idle(ctx context.Context, domain Domain) (bool, error) {
	marked, err := c.marked(ctx, domain)
	if err != nil || !marked {
		return false, err
	}

	return c.unused(domain)
}

// StopIdle turns off a machine that StartIdle started, and does nothing with the others. It reports whether somebody
// has resumed it meanwhile: then it is not turned off, and it is no longer marked.
func (c *Client) StopIdle(ctx context.Context, domain Domain) (bool, error) {
	marked, err := c.marked(ctx, domain)
	if err != nil || !marked {
		return false, err
	}

	unused, err := c.unused(domain)
	if err != nil {
		return false, err
	}

	if !unused {
		return true, c.setMark(domain, nil)
	}

	return false, c.turnOff(domain)
}

func (c *Client) marked(ctx context.Context, domain Domain) (bool, error) {
	err := c.ready(ctx)
	if err != nil {
		return false, err
	}

	_, err = c.connection.DomainGetMetadata(domain.handle, int32(libvirt.DomainMetadataElement),
		libvirt.OptString{markSpace}, libvirt.DomainAffectLive)
	// The second one means that the machine is off.
	if hasCode(err, libvirt.ErrNoDomainMetadata) || hasCode(err, libvirt.ErrOperationInvalid) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("look for the mark of the domain %q: %w", domain.Name, err)
	}

	return true, nil
}

func (c *Client) setMark(domain Domain, content libvirt.OptString) error {
	err := c.connection.DomainSetMetadata(domain.handle, int32(libvirt.DomainMetadataElement), content,
		libvirt.OptString{markPrefix}, libvirt.OptString{markSpace}, libvirt.DomainAffectLive)
	if err != nil {
		return fmt.Errorf("change the mark of the domain %q: %w", domain.Name, err)
	}

	return nil
}

// unused tells a machine that has never run from one that somebody resumed and paused again, whose memory matters. The
// first thing that any machine does is to read its disks, and the reads of the backup do not count.
func (c *Client) unused(domain Domain) (bool, error) {
	state, _, err := c.connection.DomainGetState(domain.handle, 0)
	if err != nil {
		return false, fmt.Errorf("get the state of the domain %q: %w", domain.Name, err)
	}

	// Without a name, it answers for all the disks together.
	//nolint:dogsled // The library returns every counter by itself.
	reads, _, writes, _, _, err := c.connection.DomainBlockStats(domain.handle, "")
	if err != nil {
		return false, fmt.Errorf("get the disk activity of the domain %q: %w", domain.Name, err)
	}

	return libvirt.DomainState(state) == libvirt.DomainPaused && reads == 0 && writes == 0, nil
}

func (c *Client) turnOff(domain Domain) error {
	// QEMU has to save the record of modified blocks, so it cannot be killed.
	err := c.connection.DomainDestroyFlags(domain.handle, libvirt.DomainDestroyGraceful)
	if err != nil {
		return fmt.Errorf("turn off the domain %q, which is paused: %w", domain.Name, err)
	}

	return nil
}
