package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

const workerProfilesFile = "worker-profiles.json"

var workerProfileName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

type WorkerProfile struct {
	Name    string  `json:"name"`
	Runtime Runtime `json:"runtime,omitempty"`
	Role    string  `json:"role,omitempty"`
	Kind    string  `json:"kind,omitempty"`
	Model   string  `json:"model,omitempty"`
	Effort  string  `json:"effort,omitempty"`
}

type WorkerProfileInput struct {
	Name    string   `json:"name" jsonschema:"Name of the worker profile"`
	Runtime *Runtime `json:"runtime,omitempty" jsonschema:"Worker runtime: codex, opencode or claude-code"`
	Role    *string  `json:"role,omitempty" jsonschema:"Worker role: read-only or writing"`
	Kind    *string  `json:"kind,omitempty" jsonschema:"Descriptive worker kind"`
	Model   *string  `json:"model,omitempty" jsonschema:"Exact model name where supported"`
	Effort  *string  `json:"effort,omitempty" jsonschema:"Reasoning effort where supported"`
}

type WorkerProfileName struct {
	Name string `json:"name" jsonschema:"Name of the worker profile"`
}

type WorkerProfileList struct {
	Profiles []WorkerProfile `json:"profiles"`
}

// SetWorkerProfilesDirectory selects the user state root before the service
// accepts requests. All sessions under that root share these defaults.
func (s *Service) SetWorkerProfilesDirectory(dir string) {
	s.workerProfilesDirectory = dir
}

func (s *Service) ListWorkerProfiles() (WorkerProfileList, error) {
	profiles, err := readWorkerProfiles(filepath.Join(s.workerProfilesDirectory, workerProfilesFile))
	return WorkerProfileList{Profiles: profiles}, err
}

func (s *Service) WorkerProfile(name string) (WorkerProfile, error) {
	if err := validateWorkerProfileName(name); err != nil {
		return WorkerProfile{}, err
	}

	list, err := s.ListWorkerProfiles()
	if err != nil {
		return WorkerProfile{}, err
	}
	if index := profileIndex(list.Profiles, name); index >= 0 {
		return list.Profiles[index], nil
	}

	return WorkerProfile{}, unknownWorkerProfile(name)
}

func (s *Service) SaveWorkerProfile(input WorkerProfileInput) (WorkerProfile, error) {
	return s.changeWorkerProfiles(input.Name, func(profiles []WorkerProfile, index int) ([]WorkerProfile, WorkerProfile, error) {
		if index >= 0 {
			return nil, WorkerProfile{}, fmt.Errorf("worker profile %q already exists; use profile edit or edit_worker_profile", input.Name)
		}

		profile := input.apply(WorkerProfile{Name: input.Name})
		return append(profiles, profile), profile, profile.validate()
	})
}

func (s *Service) EditWorkerProfile(input WorkerProfileInput) (WorkerProfile, error) {
	return s.changeWorkerProfiles(input.Name, func(profiles []WorkerProfile, index int) ([]WorkerProfile, WorkerProfile, error) {
		if index < 0 {
			return nil, WorkerProfile{}, unknownWorkerProfile(input.Name)
		}

		profile := input.apply(profiles[index])
		profiles[index] = profile
		return profiles, profile, profile.validate()
	})
}

func (s *Service) RemoveWorkerProfile(name string) (WorkerProfile, error) {
	return s.changeWorkerProfiles(name, func(profiles []WorkerProfile, index int) ([]WorkerProfile, WorkerProfile, error) {
		if index < 0 {
			return nil, WorkerProfile{}, unknownWorkerProfile(name)
		}

		removed := profiles[index]
		return slices.Delete(profiles, index, index+1), removed, nil
	})
}

func (s *Service) changeWorkerProfiles(name string, change func([]WorkerProfile, int) ([]WorkerProfile, WorkerProfile, error)) (WorkerProfile, error) {
	if err := validateWorkerProfileName(name); err != nil {
		return WorkerProfile{}, err
	}

	path := filepath.Join(s.workerProfilesDirectory, workerProfilesFile)
	// Serialize read, validation and replacement across service processes.
	lock, err := openPrivateProfileFile(path+".lock", unix.O_CREAT|unix.O_RDWR)
	if err != nil {
		return WorkerProfile{}, fmt.Errorf("open worker profiles lock: %w", err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return WorkerProfile{}, fmt.Errorf("lock worker profiles: %w", err)
	}

	profiles, err := readWorkerProfiles(path)
	if err != nil {
		return WorkerProfile{}, err
	}
	revised, profile, err := change(profiles, profileIndex(profiles, name))
	if err != nil {
		return WorkerProfile{}, err
	}
	if err := writeWorkerProfiles(path, revised); err != nil {
		return WorkerProfile{}, fmt.Errorf("save worker profiles to %s: %w", path, err)
	}

	return profile, nil
}

func readWorkerProfiles(path string) ([]WorkerProfile, error) {
	profiles := []WorkerProfile{}
	file, err := openPrivateProfileFile(path, unix.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return profiles, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open worker profiles %s: %w", path, err)
	}
	defer file.Close()

	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&profiles); err != nil {
		return nil, fmt.Errorf("read worker profiles %s: %w", path, err)
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF || profiles == nil {
		return nil, fmt.Errorf("worker profiles %s must contain a single JSON array", path)
	}

	seen := make(map[string]bool, len(profiles))
	for _, profile := range profiles {
		if seen[profile.Name] {
			return nil, fmt.Errorf("duplicate worker profile %q in %s; keep one definition", profile.Name, path)
		}
		if err := profile.validate(); err != nil {
			return nil, fmt.Errorf("invalid worker profiles in %s: %w", path, err)
		}

		seen[profile.Name] = true
	}

	slices.SortFunc(profiles, func(a, b WorkerProfile) int { return strings.Compare(a.Name, b.Name) })
	return profiles, nil
}

func openPrivateProfileFile(path string, flags int) (*os.File, error) {
	fd, err := unix.Open(path, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}

	file := os.NewFile(uintptr(fd), path)
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		file.Close()
		return nil, err
	}
	if int(info.Uid) != os.Geteuid() || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Mode&0777 != 0600 || info.Nlink > 1 {
		file.Close()
		return nil, fmt.Errorf("%s must be a private regular file owned by the current account with permissions 0600", path)
	}

	return file, nil
}

func writeWorkerProfiles(path string, profiles []WorkerProfile) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".worker-profiles-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	if err := json.NewEncoder(file).Encode(profiles); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}

	return os.Rename(file.Name(), path)
}

func validateWorkerProfileName(name string) error {
	if !workerProfileName.MatchString(name) {
		return fmt.Errorf("invalid worker profile name %q: use 1–64 ASCII letters, digits, hyphens or underscores, starting with a letter or digit", name)
	}

	return nil
}

func profileIndex(profiles []WorkerProfile, name string) int {
	return slices.IndexFunc(profiles, func(profile WorkerProfile) bool { return profile.Name == name })
}

func unknownWorkerProfile(name string) error {
	return fmt.Errorf("unknown worker profile %q; use profile list or list_worker_profiles", name)
}

func (input WorkerProfileInput) apply(profile WorkerProfile) WorkerProfile {
	if input.Runtime != nil {
		profile.Runtime = *input.Runtime
	}
	if input.Role != nil {
		profile.Role = *input.Role
	}
	if input.Kind != nil {
		profile.Kind = workerLabel(*input.Kind)
	}
	if input.Model != nil {
		profile.Model = *input.Model
	}
	if input.Effort != nil {
		profile.Effort = *input.Effort
	}

	return profile
}

func (profile WorkerProfile) validate() error {
	if err := validateWorkerProfileName(profile.Name); err != nil {
		return err
	}
	if profile.Model != strings.TrimSpace(profile.Model) || strings.ContainsAny(profile.Model, " \r\n\t") {
		return fmt.Errorf("worker profile %q: enter an exact model name without whitespace", profile.Name)
	}

	options := WorkerStartOptions{Runtime: profile.Runtime, Role: profile.Role, Model: profile.Model}
	if profile.Effort != "" {
		options.Effort = &profile.Effort
	}
	if _, err := resolveWorkerStart(options); err != nil {
		return fmt.Errorf("worker profile %q: %w", profile.Name, err)
	}

	return nil
}
