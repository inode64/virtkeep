package hypervisor

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"uuid"

	"github.com/digitalocean/go-libvirt"
)

// Libvirt creates the directories of the emulated TPMs with these modes.
const (
	sharedMode  = 0o711
	privateMode = 0o700
	fileMode    = 0o600
)

type identityXML struct {
	XMLName xml.Name `xml:"domain"`
	Name    string   `xml:"name"`
	UUID    string   `xml:"uuid"`
	TPM     []tpmXML `xml:"devices>tpm>backend"`
}

// Define adds a machine, which is not started. It never replaces an existing one. The TPM is the directory with the
// state of the emulated TPM, or empty; it is copied to the place where libvirt will look for it.
func (c *Client) Define(ctx context.Context, definition, tpm string) error {
	var machine identityXML

	err := xml.Unmarshal([]byte(definition), &machine)
	if err != nil {
		return fmt.Errorf("decode the domain definition: %w", err)
	}

	identifier, err := uuid.Parse(machine.UUID)
	if err != nil {
		return fmt.Errorf("read the UUID of the domain: %w", err)
	}

	err = c.requireNew(ctx, machine.Name, identifier)
	if err != nil {
		return err
	}

	for _, backend := range machine.TPM {
		if tpm == "" || backend.Source.Path != "" {
			continue
		}

		target := filepath.Join(c.tpmDirectory, identifier.String())

		err = copyTPM(tpm, target)
		if err != nil {
			return fmt.Errorf("install the state of the TPM: %w", err)
		}
	}

	_, err = c.connection.DomainDefineXMLFlags(definition, 0)
	if err != nil {
		return fmt.Errorf("define the domain %q: %w", machine.Name, err)
	}

	return nil
}

func (c *Client) requireNew(ctx context.Context, name string, identifier uuid.UUID) error {
	err := c.ready(ctx)
	if err != nil {
		return err
	}

	_, nameErr := c.connection.DomainLookupByName(name)
	_, uuidErr := c.connection.DomainLookupByUUID(libvirt.UUID(identifier))

	if nameErr == nil || uuidErr == nil {
		return fmt.Errorf("%w: %s", ErrExists, name)
	}

	if !hasCode(nameErr, libvirt.ErrNoDomain) || !hasCode(uuidErr, libvirt.ErrNoDomain) {
		return fmt.Errorf("look for the domain %q: %w", name, errors.Join(nameErr, uuidErr))
	}

	return nil
}

// copyTPM does not touch the state of another TPM. Libvirt gives the files to the user of the emulator, but that user
// still has to go through the directory.
func copyTPM(source, target string) error {
	err := os.MkdirAll(filepath.Dir(target), sharedMode) //nolint:gosec // The emulator is another user.
	if err != nil {
		return fmt.Errorf("create the directory of libvirt: %w", err)
	}

	err = os.Mkdir(target, privateMode)
	if err != nil {
		return fmt.Errorf("create the directory: %w", err)
	}

	err = errors.Join(
		copyPrivate(source, target),
		os.Chmod(target, sharedMode), //nolint:gosec // See above. What it contains is private.
	)
	if err != nil {
		return errors.Join(err, os.RemoveAll(target))
	}

	return nil
}

// copyPrivate exists because os.CopyFS lets everybody read the copies, and these are secrets.
func copyPrivate(source, target string) error {
	root, err := os.OpenRoot(target)
	if err != nil {
		return fmt.Errorf("open the directory: %w", err)
	}

	files := os.DirFS(source)

	err = fs.WalkDir(files, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}

		if entry.IsDir() {
			return root.Mkdir(path, privateMode)
		}

		content, err := fs.ReadFile(files, path)
		if err != nil {
			return fmt.Errorf("read a file: %w", err)
		}

		return root.WriteFile(path, content, fileMode)
	})

	err = errors.Join(err, root.Close())
	if err != nil {
		return fmt.Errorf("copy the files: %w", err)
	}

	return nil
}
