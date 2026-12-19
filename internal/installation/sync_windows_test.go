//go:build windows

package installation

import (
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
)

func tempUninstallKey(t *testing.T) registry.Key {
	t.Helper()
	path := `Software\CodexRM-test-` + strings.ReplaceAll(t.Name(), "/", "-")
	key, _, err := registry.CreateKey(registry.CURRENT_USER, path, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = key.Close()
		_ = registry.DeleteKey(registry.CURRENT_USER, path)
	})
	return key
}

func TestWriteInstalledVersionUpdatesInnoEntry(t *testing.T) {
	key := tempUninstallKey(t)
	if err := key.SetStringValue("DisplayName", "CodexRM 0.6.44"); err != nil {
		t.Fatal(err)
	}
	if err := key.SetStringValue("DisplayVersion", "0.6.44"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"MajorVersion", "MinorVersion", "VersionMajor", "VersionMinor"} {
		if err := key.SetDWordValue(name, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeInstalledVersion(key, "1.7.8"); err != nil {
		t.Fatal(err)
	}
	name, _, err := key.GetStringValue("DisplayName")
	if err != nil || name != "CodexRM 1.7.8" {
		t.Fatalf("DisplayName = %q, %v", name, err)
	}
	version, _, err := key.GetStringValue("DisplayVersion")
	if err != nil || version != "1.7.8" {
		t.Fatalf("DisplayVersion = %q, %v", version, err)
	}
	for name, want := range map[string]uint32{"MajorVersion": 1, "MinorVersion": 7, "VersionMajor": 1, "VersionMinor": 7} {
		got, _, err := key.GetIntegerValue(name)
		if err != nil || uint32(got) != want {
			t.Fatalf("%s = %d, %v; want %d", name, got, err, want)
		}
	}
}

func TestWriteInstalledVersionKeepsLegacyDisplayName(t *testing.T) {
	key := tempUninstallKey(t)
	if err := key.SetStringValue("DisplayName", "CodexRM"); err != nil {
		t.Fatal(err)
	}
	if err := writeInstalledVersion(key, "1.7.8"); err != nil {
		t.Fatal(err)
	}
	name, _, err := key.GetStringValue("DisplayName")
	if err != nil || name != "CodexRM" {
		t.Fatalf("DisplayName = %q, %v", name, err)
	}
	version, _, err := key.GetStringValue("DisplayVersion")
	if err != nil || version != "1.7.8" {
		t.Fatalf("DisplayVersion = %q, %v", version, err)
	}
}

func TestWriteInstalledVersionIgnoresNonNumericVersion(t *testing.T) {
	key := tempUninstallKey(t)
	if err := key.SetStringValue("DisplayName", "CodexRM dev"); err != nil {
		t.Fatal(err)
	}
	if err := key.SetDWordValue("MajorVersion", 6); err != nil {
		t.Fatal(err)
	}
	if err := writeInstalledVersion(key, "dev"); err != nil {
		t.Fatal(err)
	}
	name, _, err := key.GetStringValue("DisplayName")
	if err != nil || name != "CodexRM dev" {
		t.Fatalf("DisplayName = %q, %v", name, err)
	}
	if major, _, err := key.GetIntegerValue("MajorVersion"); err != nil || major != 6 {
		t.Fatalf("MajorVersion = %d, %v; want 6", major, err)
	}
}