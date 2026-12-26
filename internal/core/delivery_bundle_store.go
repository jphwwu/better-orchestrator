package core

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// The files of the delivery bundles: one per unconfirmed bundle or single
// wait's ack ID, and the confirmed IDs. delivery_bundle.go decides what they
// hold and when they are written.

// bundleDirectory holds the unconfirmed delivery bundles and the confirmed
// IDs, inside the service's state directory. A private service's state
// directory is its session's, so its bundles stay with its session ID.
const bundleDirectory = "delivery-bundles"

const confirmedAcksFile = "confirmed.json"

// bundleFileLimit bounds what a service start reads of one bundle file.
const bundleFileLimit = 64 << 20

func (s *Service) bundleDirectoryPath() string {
	return filepath.Join(s.stateDir, bundleDirectory)
}

// writeBundleFile syncs the content to disk before replacing the file atomically.
func (s *Service) writeBundleFile(name string, value any) error {
	if s.historyCheck {
		return nil
	}
	directory := s.bundleDirectoryPath()
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(directory, ".bundle-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	if err := json.NewEncoder(file).Encode(value); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(directory, name))
}

func (s *Service) removeBundleFile(id string) error {
	// Confirmed IDs are loaded from disk. A malformed record must not turn
	// retention cleanup into deletion of an unrelated state file.
	if filepath.Base(id) != id || (!strings.HasPrefix(id, "bundle_") && !strings.HasPrefix(id, "ack_")) {
		return errors.New("invalid delivery bundle ID")
	}
	if s.historyCheck {
		return nil
	}
	err := os.Remove(filepath.Join(s.bundleDirectoryPath(), id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// writeConfirmedAcksLocked retains a confirmed ID until its retention has
// passed and no leftover bundle file can be restored under it.
func (s *Service) writeConfirmedAcksLocked() error {
	s.pruneConfirmedAcksLocked()
	return s.writeBundleFile(confirmedAcksFile, s.confirmedAcks)
}

func (s *Service) pruneConfirmedAcksLocked() {
	cutoff := s.currentTime().Add(-confirmedAckRetention)
	for id, confirmed := range s.confirmedAcks {
		if !confirmed.At.Before(cutoff) {
			continue
		}
		// A failed removal may have left a confirmed bundle behind. Forgetting
		// the confirmation while its file exists can replay the old bundle on
		// the next service start, even though its result was delivered.
		if err := s.removeBundleFile(id); err != nil {
			log.Printf("retain confirmed ack %s: remove its bundle file: %v", id, err)
			continue
		}
		delete(s.confirmedAcks, id)
	}
}

// restoreBundles loads the bundles a previous run of the service issued and
// nobody confirmed. Their requests stay out of new bundles of their owners
// until the ack. A single wait's ack can still confirm questions and stalls
// in a replayed bundle after the live events end.
// A file it cannot read, or one with another mode or owner than the
// service writes, is skipped with a note in the log: the service still starts.
// A request of a skipped bundle goes into a new bundle, and an ID of a
// skipped confirmed file is refused when it comes back as an ack.
func (s *Service) restoreBundles() {
	directory := s.bundleDirectoryPath()
	s.confirmedAcks = make(map[string]confirmedAck)
	s.bundles = make(map[string]*deliveryBundle)
	changed := false
	data, err := readPrivateFile(filepath.Join(directory, confirmedAcksFile), bundleFileLimit)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		log.Printf("skip %s, the confirmed ack IDs: %v", confirmedAcksFile, err)
		changed = true
	default:
		if err := json.Unmarshal(data, &s.confirmedAcks); err != nil {
			log.Printf("skip %s, the confirmed ack IDs: %v", confirmedAcksFile, err)
			s.confirmedAcks = make(map[string]confirmedAck)
			changed = true
		}
	}

	entries, err := os.ReadDir(directory)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("skip the delivery bundles in %s: %v", directory, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == confirmedAcksFile || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		var bundle deliveryBundle
		data, err := readPrivateFile(filepath.Join(directory, name), bundleFileLimit)
		if err == nil {
			err = json.Unmarshal(data, &bundle)
		}
		if err == nil && bundle.ID+".json" != name {
			err = errors.New("its ID does not match the file name")
		}
		if err != nil {
			log.Printf("skip delivery bundle %s: %v", name, err)
			continue
		}
		s.bundleSequence = max(s.bundleSequence, bundle.Sequence)
		if _, confirmed := s.confirmedAcks[bundle.ID]; confirmed {
			if err := s.removeBundleFile(bundle.ID); err != nil {
				log.Printf("remove confirmed delivery bundle %s: %v", bundle.ID, err)
			}
			continue
		}
		// A replay uses the saved status, independent of request history.
		for i := range bundle.Content {
			filterRestoredOutput(&bundle.Content[i].Request)
		}
		s.bundles[bundle.ID] = &bundle
	}
	s.pruneSingleAcksLocked()

	before := len(s.confirmedAcks)
	s.pruneConfirmedAcksLocked()
	if changed || before != len(s.confirmedAcks) {
		if err := s.writeConfirmedAcksLocked(); err != nil {
			log.Printf("record the confirmed ack IDs: %v", err)
		}
	}
}
