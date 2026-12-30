package config

import (
	"errors"
	"strings"
	"testing"
)

func TestRotation(t *testing.T) {
	t.Parallel()

	identifier := strings.Repeat("a", 64)
	valid := "restic: {repository: /mnt/usb/stock, rotation: {mount: /mnt/usb, ids: [" + identifier + "]}}"

	settings := defaults()

	err := settings.decode([]byte(valid))
	if err != nil || settings.Restic.Rotation == nil || settings.Restic.Rotation.IDs[0] != identifier {
		t.Fatalf("valid rotation: %v, %v", settings.Restic.Rotation, err)
	}

	for _, text := range []string{
		"restic: {rotation: null}",
		"restic: {rotation: {}}",
		strings.Replace(valid, identifier, "", 1),
		strings.Replace(valid, "ids:", "retire: ["+identifier+"], ids:", 1),
		strings.Replace(valid, "ids:", "retire: [short], ids:", 1),
		strings.Replace(valid, identifier, "short", 1),
		strings.Replace(valid, identifier, identifier+","+identifier, 1),
		strings.Replace(valid, identifier, strings.ToUpper(identifier), 1),
		strings.Replace(valid, "/mnt/usb/stock", "/mnt/usb2/stock", 1),
		strings.Replace(valid, "/mnt/usb/stock", "/mnt/usb/../stock", 1),
		strings.Replace(valid, "/mnt/usb/stock", "rest:https://example.org/", 1),
		strings.Replace(valid, "mount: /mnt/usb", "mount: /", 1),
		strings.Replace(valid, "mount: /mnt/usb", "mount: usb", 1),
		strings.Replace(valid, "restic:", "secondaries:\n  usb:", 1),
	} {
		invalid := defaults()

		err := invalid.decode([]byte(text))
		if !errors.Is(err, errInvalid) {
			t.Errorf("expected invalid rotation for %q, got %v", text, err)
		}
	}
}
