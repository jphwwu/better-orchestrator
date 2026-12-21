package core

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExpiredConfirmationCannotExposeALeftoverBundle(t *testing.T) {
	t.Parallel()
	for _, blocked := range []bool{false, true} {
		name := "leftover-file"
		if blocked {
			name = "deletion-still-fails"
		}
		t.Run(name, func(t *testing.T) {
			f := newBundleFixture(t, "request_1")
			bundle := f.wait(bundleOwner, "")
			path := filepath.Join(f.bundleDirectoryPath(), bundle.ID+".json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.AckDelivery(bundleOwner, false, bundle.ID); err != nil {
				t.Fatal(err)
			}
			// Simulate a confirmed bundle file that survived the deletion.
			if blocked {
				// A nonempty directory guarantees a deletion failure even
				// when the tests run with elevated filesystem privileges.
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "keep"), data, 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			f.clock = f.clock.Add(8 * 24 * time.Hour)
			if err := f.writeConfirmedAcksLocked(); err != nil {
				t.Fatal(err)
			}
			if blocked {
				if _, kept := f.confirmedAcks[bundle.ID]; !kept {
					t.Fatal("forgot the confirmed ID although its leftover cannot be removed")
				}
				if err := os.Remove(filepath.Join(path, "keep")); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			f.restart()
			f.requireBlocks(bundleOwner, "")
			if !f.delivered("request_1") {
				t.Fatal("the confirmed result became undelivered")
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatalf("the leftover file was not removed: %v", err)
			}
		})
	}
}

func TestExpiredCorruptConfirmationCannotRemoveOtherStateRecord(t *testing.T) {
	t.Parallel()
	f := newBundleFixture(t, "request_1")
	// A damaged confirmed-ID file can contain a path rather than an ID.
	// Retention must never delete anything outside the bundle directory.
	f.confirmedAcks["../request_1"] = confirmedAck{Owner: bundleOwner, At: f.clock.Add(-8 * 24 * time.Hour)}
	if err := os.MkdirAll(f.bundleDirectoryPath(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := f.writeConfirmedAcksLocked(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.state, "request_1.json")); err != nil {
		t.Fatalf("a corrupt confirmation removed another state record: %v", err)
	}
}
