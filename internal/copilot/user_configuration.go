package copilot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const (
	mcpConfigFile         = "mcp-config.json"
	importReceiptFile     = "bo-configuration.json"
	maxConfigurationBytes = 64 << 20
)

// CheckConfigurationOptions checks the choices after the profile is applied.
// It does not open the owner's files.
func CheckConfigurationOptions(access worker.StartAccess) error {
	switch access.CopilotConfig {
	case "", "isolated":
	case "user":
		if access.MCPServers != nil || access.Skills != nil {
			return errors.New("copilot_config user cannot be combined with mcp_servers or skills")
		}
	default:
		return errors.New("copilot_config must be isolated or user")
	}
	return nil
}

func importsConfiguration(access worker.StartAccess) bool {
	return access.CopilotConfig == "user" || len(access.MCPServers) != 0 || len(access.Skills) != 0
}

func (b Backend) configurationSource() (string, error) {
	if b.UserConfiguration != "" {
		return b.UserConfiguration, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("cannot locate the owner's Copilot configuration directory")
	}
	return filepath.Join(home, ".copilot"), nil
}

// ValidateConfiguration checks the owner's selection before admission. Open
// checks it again against the actual checkout before launching any process.
func (b Backend) ValidateConfiguration(access worker.StartAccess, repository string) error {
	if err := CheckConfigurationOptions(access); err != nil || !importsConfiguration(access) {
		return err
	}
	source, err := b.configurationSource()
	if err != nil {
		return err
	}
	config, err := readUserConfiguration(source, access, repository)
	if config != nil {
		config.root.Close()
	}
	return err
}

type userConfiguration struct {
	root    *os.Root
	entries []string
	mcp     json.RawMessage
	skipped []string
}

// prepareConfiguration creates one snapshot per worker. Restoring or
// replacing its session uses only that snapshot.
func prepareConfiguration(source, home, checkout string, access worker.StartAccess) (importedMCP, error) {
	if source == "" {
		return importedMCP{}, nil
	}
	receipt := filepath.Join(home, importReceiptFile)
	data, err := readRegularFile(receipt, maxConfigurationBytes)
	if err == nil {
		var m importedMCP
		if json.Unmarshal(data, &m.skipped) != nil {
			return importedMCP{}, errors.New("invalid Copilot configuration import receipt")
		}
		m.secrets, err = importedMCPSecrets(home, checkout)
		return m, err
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return importedMCP{}, errors.New("cannot read the Copilot configuration import receipt")
	}

	config, err := readUserConfiguration(source, access, checkout)
	if err != nil {
		return importedMCP{}, err
	}
	defer config.root.Close()
	if err := config.install(home); err != nil {
		return importedMCP{}, err
	}
	secrets, err := importedMCPSecrets(home, checkout)
	return importedMCP{skipped: config.skipped, secrets: secrets}, err
}

// checkConfigurationHome protects the source even if the state or source
// directory was configured to overlap it.
func checkConfigurationHome(source, home string) error {
	if source == "" {
		return nil
	}
	owner, err := sandbox.CanonicalPath(source)
	if err != nil {
		return errors.New("cannot resolve the owner's Copilot configuration directory")
	}
	destination, err := sandbox.CanonicalPath(home)
	if err != nil || containsPath(owner, destination) || containsPath(destination, owner) {
		return errors.New("the worker's Copilot home must be separate from the owner's configuration directory")
	}
	return nil
}

func containsPath(directory, path string) bool {
	return contains(strings.ToLower(directory), strings.ToLower(path))
}

func readUserConfiguration(source string, access worker.StartAccess, checkout string) (_ *userConfiguration, err error) {
	info, err := os.Lstat(source)
	if err != nil || !info.IsDir() {
		if errors.Is(err, fs.ErrNotExist) && access.CopilotConfig != "user" {
			return nil, unknownConfigurationName(access, nil, nil)
		}
		return nil, errors.New("the owner's Copilot configuration directory must exist and must not be a link")
	}
	root, err := os.OpenRoot(source)
	if err != nil {
		return nil, errors.New("cannot open the owner's Copilot configuration directory")
	}
	defer func() {
		if err != nil {
			root.Close()
		}
	}()
	config := &userConfiguration{root: root}
	// Inspect link targets only within the configuration root. Runtime
	// state is never imported. Internal relative links are copied as files
	// or directories, and stay within their configuration tree.
	if err := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return errors.New("cannot inspect the owner's Copilot configuration")
		}
		if name != "." && isRuntimeConfigurationPath(name) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			target, err := root.Readlink(name)
			if err != nil || !sameConfigurationTree(name, target) {
				return errors.New("the owner's Copilot configuration has a link outside its import tree")
			}
			if _, err := root.Stat(name); err != nil {
				return errors.New("the owner's Copilot configuration has a link outside its import tree or an unreadable link")
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	var servers map[string]json.RawMessage
	if access.CopilotConfig == "user" || len(access.MCPServers) > 0 {
		data, err := readConfigurationFile(root, mcpConfigFile, maxConfigurationBytes)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, errors.New("cannot read the owner's mcp-config.json")
		}
		if err == nil {
			servers, err = decodeMCPServers(data)
			if err != nil {
				return nil, err
			}
		}
	}
	var skills []string
	if access.CopilotConfig != "user" && len(access.Skills) > 0 {
		skills, err = availableSkills(root)
		if err != nil {
			return nil, err
		}
	}
	if err := unknownConfigurationName(access, slices.Sorted(maps.Keys(servers)), skills); err != nil {
		return nil, err
	}
	if access.CopilotConfig == "user" {
		entries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			return nil, errors.New("cannot list the owner's Copilot configuration")
		}
		for _, entry := range entries {
			if name := entry.Name(); name != mcpConfigFile && !isRuntimeConfigurationPath(name) {
				config.entries = append(config.entries, name)
			}
		}
	} else {
		for _, name := range access.Skills {
			config.entries = append(config.entries, filepath.Join("skills", name))
		}
		servers = selectServers(servers, access.MCPServers)
	}
	if servers != nil {
		config.skipped, err = filterMCPServers(servers, checkout)
		if err != nil {
			return nil, err
		}
		config.mcp, err = json.Marshal(struct {
			Servers map[string]json.RawMessage `json:"mcpServers"`
		}{servers})
		if err != nil {
			return nil, errors.New("cannot encode imported MCP servers")
		}
	}
	return config, nil
}

func isRuntimeConfigurationPath(name string) bool {
	switch strings.ToLower(name) {
	case sessionStateDirectory, processFile, commandsDirectory, importReceiptFile, "logs", "history", "history.jsonl", "command-history-state.json", "session-store.db", "session-store.db-shm", "session-store.db-wal":
		return true
	}
	return false
}

// A skill is assumed to be a directory named by the option and to contain
// SKILL.md, with optional supporting files below it.
func availableSkills(root *os.Root) ([]string, error) {
	entries, err := fs.ReadDir(root.FS(), "skills")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("cannot list the owner's Copilot skills")
	}
	var names []string
	for _, entry := range entries {
		info, err := root.Stat(filepath.Join("skills", entry.Name(), "SKILL.md"))
		if err == nil && info.Mode().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func unknownConfigurationName(access worker.StartAccess, servers, skills []string) error {
	var failures []error
	for _, options := range []struct {
		kind              string
		wanted, available []string
	}{{"MCP server", access.MCPServers, servers}, {"skill", access.Skills, skills}} {
		for _, name := range options.wanted {
			if !slices.Contains(options.available, name) {
				available := "(none)"
				if len(options.available) > 0 {
					available = strings.Join(options.available, ", ")
				}
				failures = append(failures, fmt.Errorf("unknown %s %q; available names: %s", options.kind, name, available))
			}
		}
	}
	return errors.Join(failures...)
}

func (c *userConfiguration) install(home string) error {
	staging, err := os.MkdirTemp(home, ".bo-configuration-")
	if err != nil {
		return errors.New("cannot stage the worker's Copilot configuration")
	}
	defer os.RemoveAll(staging)
	left := int64(maxConfigurationBytes)
	for _, name := range c.entries {
		if err := c.copyEntry(name, staging, &left, 0); err != nil {
			return err
		}
	}
	if c.mcp != nil {
		if err := os.WriteFile(filepath.Join(staging, mcpConfigFile), c.mcp, 0o600); err != nil {
			return errors.New("cannot write the worker's mcp-config.json")
		}
	}
	entries, err := os.ReadDir(staging)
	if err != nil {
		return errors.New("cannot list the staged Copilot configuration")
	}
	var installed []string
	defer func() {
		if err != nil {
			for _, name := range installed {
				_ = os.RemoveAll(filepath.Join(home, name))
			}
		}
	}()
	for _, entry := range entries {
		dest := filepath.Join(home, entry.Name())
		if _, exists := os.Lstat(dest); !errors.Is(exists, fs.ErrNotExist) {
			err = errors.New("a Copilot configuration entry already exists in the worker's home")
			return err
		}
		if err = os.Rename(filepath.Join(staging, entry.Name()), dest); err != nil {
			return errors.New("cannot install the worker's Copilot configuration")
		}
		installed = append(installed, entry.Name())
	}
	receipt, err := json.Marshal(c.skipped)
	if err == nil {
		err = replaceFile(filepath.Join(home, importReceiptFile), receipt)
	}
	if err != nil {
		return errors.New("cannot record the worker's Copilot configuration import")
	}
	return nil
}

func (c *userConfiguration) copyEntry(name, staging string, left *int64, depth int) error {
	if depth > 32 {
		return errors.New("the owner's Copilot configuration is too deeply nested")
	}
	info, err := c.root.Lstat(name)
	if err == nil && info.Mode()&fs.ModeSymlink != 0 {
		target, linkErr := c.root.Readlink(name)
		// In particular no skill may include a link to mcp-config.json.
		if linkErr != nil || !sameConfigurationTree(name, target) {
			return errors.New("the owner's Copilot configuration has a link outside its import tree")
		}
		info, err = c.root.Stat(name)
	}
	if err != nil {
		return errors.New("cannot inspect an entry of the owner's Copilot configuration")
	}
	dest := filepath.Join(staging, name)
	if info.IsDir() {
		entries, err := fs.ReadDir(c.root.FS(), name)
		if err != nil || os.MkdirAll(dest, 0o700) != nil {
			return errors.New("cannot copy a directory of the owner's Copilot configuration")
		}
		for _, entry := range entries {
			if err := c.copyEntry(filepath.Join(name, entry.Name()), staging, left, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := copyConfigurationFile(c.root, name, dest, info.Mode(), left); err != nil {
		return errors.New("cannot copy a file of the owner's Copilot configuration")
	}
	return nil
}

func sameConfigurationTree(name, target string) bool {
	resolved := filepath.Join(filepath.Dir(name), target)
	if filepath.IsAbs(target) || !filepath.IsLocal(resolved) {
		return false
	}
	group, _, _ := strings.Cut(name, string(filepath.Separator))
	other, _, _ := strings.Cut(resolved, string(filepath.Separator))
	return group == other
}

func copyConfigurationFile(root *os.Root, name, dest string, mode fs.FileMode, left *int64) error {
	data, err := readConfigurationFile(root, name, *left)
	if err != nil {
		return err
	}
	*left -= int64(len(data))
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0o600|mode&0o100)
}

func readConfigurationFile(root *os.Root, name string, limit int64) ([]byte, error) {
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || stat.Nlink != 1 || info.Size() > limit {
		return nil, errors.New("the configuration file must be regular, private to its tree and within the size limit")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("the configuration exceeds the size limit")
	}
	return data, err
}
