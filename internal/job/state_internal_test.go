package job

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeFile(t *testing.T, elements ...string) string {
	t.Helper()

	name := filepath.Join(elements...)

	err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, []byte(name), 0o600))
	if err != nil {
		t.Fatal(err)
	}

	return name
}

func TestReadState(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	domain := testDomain(testDisk)
	domain.Firmware = writeFile(t, directory, "vars.fd")
	domain.TPM = filepath.Join(directory, "tpm")
	permanent := writeFile(t, domain.TPM, "tpm2", "tpm2-00.permall")
	writeFile(t, domain.TPM, "tpm2", ".lock")
	writeFile(t, domain.TPM, "tpm2", "TMP2-00.permall")

	files, err := readState(t.Context(), domain)
	if err != nil {
		t.Fatal(err)
	}

	names := make([]string, 0, len(files))
	for _, file := range files {
		names = append(names, file.name)
	}

	want := []string{"meta/domain.xml", "meta/nvram.fd", "meta/tpm/tpm2/tpm2-00.permall"}
	if !slices.Equal(names, want) || string(files[2].data) != permanent {
		t.Errorf("files = %v, want %v", names, want)
	}

	domain.TPM = permanent

	files, err = readState(t.Context(), domain)
	if err != nil || len(files) != 3 || files[2].name != "meta/tpm/tpm2-00.permall" {
		t.Errorf("a TPM in a single file gave %v, %v", files, err)
	}
}

// TestReadStateDoesNotLeaveTheDirectory plants what a compromised QEMU could: a link to a file that only root reads.
func TestReadStateDoesNotLeaveTheDirectory(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	secret := writeFile(t, directory, "secret")
	link := filepath.Join(directory, "nvram", "vars.fd")

	err := errors.Join(os.Mkdir(filepath.Dir(link), 0o700), os.Symlink(secret, link))
	if err != nil {
		t.Fatal(err)
	}

	domain := testDomain(testDisk)
	domain.Firmware = link

	err = CheckState(t.Context(), domain)
	if !errors.Is(err, errStateFile) {
		t.Errorf("error = %v, want errStateFile", err)
	}
}

func TestStateFileGrows(t *testing.T) {
	t.Parallel()

	const data = "1234"

	got, err := readStateData(strings.NewReader(data), int64(len(data)))
	if err != nil || string(got) != data {
		t.Errorf("exact limit: %q, %v", got, err)
	}

	got, err = readStateData(strings.NewReader(data+"5"), int64(len(data)))
	if !errors.Is(err, errStateFile) || got != nil {
		t.Errorf("growth beyond the limit returned %d bytes, %v", len(got), err)
	}
}
