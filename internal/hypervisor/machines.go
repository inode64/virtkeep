package hypervisor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"uuid"

	"github.com/digitalocean/go-libvirt"
)

// Machine is an entry of the list of virtual machines.
type Machine struct {
	Name    string    `json:"name"`
	Disks   []Disk    `json:"disks"`
	Tags    []string  `json:"tags,omitzero"`
	UUID    uuid.UUID `json:"uuid"`
	Running bool      `json:"running"`
}

// Discovered identifies a local domain and its metadata for automatic selection.
type Discovered struct {
	Name    string
	Tags    []string
	UUID    uuid.UUID
	Running bool
}

// Disk is a disk of a machine.
type Disk struct {
	Name   string `json:"name"`
	Format string `json:"format"`
	Source string `json:"source"`
	// Problem says why the disk cannot be backed up. It is empty when it can.
	Problem string `json:"problem,omitzero"`
	// Size is what the machine sees. It is zero when libvirt cannot tell.
	Size uint64 `json:"size"`
	// Whole tells that every backup reads the disk whole, because its modified blocks cannot be recorded.
	Whole bool `json:"whole"`
}

// Machines lists all machines and their disks, including those omitted from backups.
func (c *Client) Machines(ctx context.Context, selection func(name string) DiskSelection) ([]Machine, error) {
	handles, err := c.domains(ctx)
	if err != nil {
		return nil, err
	}

	machines := make([]Machine, 0, len(handles))

	for _, handle := range handles {
		machine, err := c.machine(ctx, handle, selection(handle.Name))
		if hasCode(err, libvirt.ErrNoDomain) {
			// It was removed after the list was made.
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("inspect the domain %q: %w", handle.Name, err)
		}

		machines = append(machines, machine)
	}

	slices.SortFunc(machines, func(a, b Machine) int { return cmp.Compare(a.Name, b.Name) })

	return machines, nil
}

func (c *Client) machine(ctx context.Context, handle libvirt.Domain, selection DiskSelection) (Machine, error) {
	err := c.ready(ctx)
	if err != nil {
		return Machine{}, err
	}

	active, err := c.connection.DomainIsActive(handle)
	if err != nil {
		return Machine{}, fmt.Errorf("get the state: %w", err)
	}

	description, err := c.connection.DomainGetXMLDesc(handle, 0)
	if err != nil {
		return Machine{}, fmt.Errorf("get the definition: %w", err)
	}

	machine := Machine{Name: handle.Name, UUID: uuid.UUID(handle.UUID), Running: active != 0, Disks: nil, Tags: nil}

	machine.Disks, machine.Tags, err = parseMachine(description, selection, c.volumeResolver(ctx))
	if err != nil {
		return Machine{}, err
	}

	for index := range machine.Disks {
		disk := &machine.Disks[index]

		_, disk.Size, _, err = c.connection.DomainGetBlockInfo(handle, disk.Name, 0)

		// An empty CD-ROM drive or a missing image does not hide the other disks.
		if _, refused := errors.AsType[libvirt.Error](err); err != nil && !refused {
			return Machine{}, fmt.Errorf("get the size of %s: %w", disk.Name, err)
		}
	}

	return machine, nil
}

// DiskSize returns the capacity visible to the guest before any backup job is started.
func (c *Client) DiskSize(ctx context.Context, domain Domain, disk string) (uint64, error) {
	err := c.ready(ctx)
	if err != nil {
		return 0, err
	}

	_, capacity, _, err := c.connection.DomainGetBlockInfo(domain.handle, disk, 0)
	if err != nil {
		return 0, fmt.Errorf("get the size of %s: %w", disk, err)
	}

	return capacity, nil
}

func parseMachine(
	description string, selection DiskSelection, resolve func(diskSourceXML) string,
) ([]Disk, []string, error) {
	var definition domainXML

	err := decodeDomain(description, &definition)
	if err != nil {
		return nil, nil, err
	}

	disks := make([]Disk, 0, len(definition.Disks))

	for _, device := range definition.Disks {
		problem := cmp.Or(device.omission(selection), device.obstacle())

		disks = append(disks, Disk{
			Name: device.Target.Name, Format: device.Driver.Type, Source: device.Source.String(), Problem: problem,
			Size: 0, Whole: problem == "" && !device.resolved(resolve).recordable(),
		})
	}

	return disks, extractTags(definition), nil
}

// Discover lists local domains with their running state and discovery tags, without inspecting disk sizes.
func (c *Client) Discover(ctx context.Context) ([]Discovered, error) {
	handles, err := c.domains(ctx)
	if err != nil {
		return nil, err
	}

	discovered := make([]Discovered, 0, len(handles))

	for _, handle := range handles {
		item, err := c.discoverDomain(ctx, handle)
		if hasCode(err, libvirt.ErrNoDomain) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("inspect the domain %q: %w", handle.Name, err)
		}

		discovered = append(discovered, item)
	}

	slices.SortFunc(discovered, func(a, b Discovered) int { return cmp.Compare(a.Name, b.Name) })

	return discovered, nil
}

func (c *Client) discoverDomain(ctx context.Context, handle libvirt.Domain) (Discovered, error) {
	err := c.ready(ctx)
	if err != nil {
		return Discovered{}, err
	}

	active, err := c.connection.DomainIsActive(handle)
	if err != nil {
		return Discovered{}, fmt.Errorf("get the state: %w", err)
	}

	description, err := c.connection.DomainGetXMLDesc(handle, 0)
	if err != nil {
		return Discovered{}, fmt.Errorf("get the definition: %w", err)
	}

	var definition domainXML

	err = decodeDomain(description, &definition)
	if err != nil {
		return Discovered{}, err
	}

	return Discovered{
		Name:    handle.Name,
		UUID:    uuid.UUID(handle.UUID),
		Running: active != 0,
		Tags:    extractTags(definition),
	}, nil
}

func (c *Client) domains(ctx context.Context) ([]libvirt.Domain, error) {
	err := c.ready(ctx)
	if err != nil {
		return nil, err
	}

	const everything = libvirt.ConnectListDomainsActive | libvirt.ConnectListDomainsInactive

	handles, _, err := c.connection.ConnectListAllDomains(1, everything)
	if err != nil {
		return nil, fmt.Errorf("list the domains: %w", err)
	}

	return handles, nil
}

// DomainIDs includes inactive domains without reading their disks or XML.
func (c *Client) DomainIDs(ctx context.Context) (map[string]string, error) {
	handles, err := c.domains(ctx)
	if err != nil {
		return nil, err
	}

	ids := make(map[string]string, len(handles))
	for _, handle := range handles {
		ids[handle.Name] = uuid.UUID(handle.UUID).String()
	}

	return ids, nil
}
