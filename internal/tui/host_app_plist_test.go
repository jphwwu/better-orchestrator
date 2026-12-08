package tui

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"
)

func TestBundleFromPlistReadsBooleansWhateverTheirType(t *testing.T) {
	tests := []struct {
		name   string
		values map[string]string
		want   appBundle
		ok     bool
	}{
		{"plain app", map[string]string{"CFBundleIdentifier": "com.apple.Terminal"}, appBundle{ID: "com.apple.Terminal"}, true},
		{"background boolean", map[string]string{"CFBundleIdentifier": "a.b", "LSBackgroundOnly": "true"}, appBundle{ID: "a.b", Background: true}, true},
		{"string typed boolean", map[string]string{"CFBundleIdentifier": "a.b", "LSUIElement": "YES"}, appBundle{ID: "a.b", Background: true}, true},
		{"number typed boolean", map[string]string{"CFBundleIdentifier": "a.b", "LSUIElement": "1"}, appBundle{ID: "a.b", Background: true}, true},
		{"false boolean", map[string]string{"CFBundleIdentifier": "a.b", "LSUIElement": "false"}, appBundle{ID: "a.b"}, true},
		{"no bundle ID", map[string]string{"LSUIElement": "true"}, appBundle{}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := bundleFromPlist(func(key string) (string, bool) {
				value, found := test.values[key]
				return value, found
			})
			if got != test.want || ok != test.ok {
				t.Fatalf("bundleFromPlist = %+v, %v; want %+v, %v", got, ok, test.want, test.ok)
			}
		})
	}
}

// An Info.plist with <date> and <data> entries cannot be converted to JSON,
// which is how the app used to be read; extracting single keys still works.
func TestReadAppBundleToleratesDateAndDataEntries(t *testing.T) {
	if goruntime.GOOS != "darwin" {
		t.Skip("plutil ships with macOS")
	}

	app := filepath.Join(t.TempDir(), "Odd.app")
	if err := os.MkdirAll(filepath.Join(app, "Contents"), 0755); err != nil {
		t.Fatal(err)
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
	<key>CFBundleIdentifier</key><string>com.example.odd</string>
	<key>BuildDate</key><date>2026-12-08T10:00:00Z</date>
	<key>Blob</key><data>AAEC</data>
	<key>LSUIElement</key><string>YES</string>
</dict></plist>`
	if err := os.WriteFile(filepath.Join(app, "Contents", "Info.plist"), []byte(plist), 0644); err != nil {
		t.Fatal(err)
	}

	bundle, ok := readAppBundle(app)
	if !ok || bundle.ID != "com.example.odd" || !bundle.Background {
		t.Fatalf("readAppBundle = %+v, %v; want the app, as a background app", bundle, ok)
	}
	if _, ok := readAppBundle(filepath.Join(t.TempDir(), "Missing.app")); ok {
		t.Fatal("an app without an Info.plist was read")
	}
}
