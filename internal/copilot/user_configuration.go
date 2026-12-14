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
	importStageDirectory  = ".bo-configuration-stage"
	maxConfigurationBytes = 64 << 20
)

// CheckConfigurationOptions checks the choices after the profile is applied.
// It does not open the owner's files.
func CheckConfigurationOptions(access worker.StartAccess) error {
	switch access.CopilotConfig {
	case "", "isolated":
	case "user":
		if len(access.MCPServers) != 0 || len(access.Skills) != 0 {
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
	config, err := readUserConfiguration(source, access, mcpImportPaths{checkout: repository, writesCheckout: true})
	if err != nil {
		return err
	}
	defer config.root.Close()
	// Inspect the same files at admission and when installing the copy.
	return config.walk("")
}

type userConfiguration struct {
	root     *os.Root
	entries  []string
	mcp      map[string]json.RawMessage
	imported importedMCP
}

// installedImport is what an import put into the worker's home. The receipt
// keeps it, because a file that merely lies there proves no import.
type installedImport struct {
	// Servers is set for a server configuration, also one whose servers were
	// all skipped, and SkillFiles for a skills directory.
	Servers    bool `json:"servers,omitempty"`
	SkillFiles bool `json:"skill_files,omitempty"`
}

type configurationReceipt struct {
	installedImport
	Skipped []worker.MCPServerStatus `json:"skipped"`
}

const skillsDirectory = "skills"

var userConfigurationEntries = []string{skillsDirectory, "copilot-instructions.md", "instructions"}

// prepareConfiguration creates one snapshot per worker. Restoring or
// replacing its session uses only that snapshot.
func prepareConfiguration(source string, access worker.StartAccess, paths mcpImportPaths) (importedMCP, error) {
	if source == "" {
		return importedMCP{}, nil
	}
	receipt := filepath.Join(paths.home, importReceiptFile)
	data, err := readRegularFile(receipt, maxConfigurationBytes)
	if err == nil {
		var saved *configurationReceipt
		if json.Unmarshal(data, &saved) != nil || saved == nil {
			return importedMCP{}, errors.New("invalid Copilot configuration import receipt; start a new worker")
		}
		return restoreConfiguration(*saved, access, paths)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return importedMCP{}, errors.New("cannot read the Copilot configuration import receipt")
	}

	config, err := readUserConfiguration(source, access, paths)
	if err != nil {
		return importedMCP{}, err
	}
	defer config.root.Close()
	if err := config.install(paths); err != nil {
		return importedMCP{}, err
	}
	return config.imported, nil
}

func restoreConfiguration(receipt configurationReceipt, access worker.StartAccess, paths mcpImportPaths) (importedMCP, error) {
	data, err := readRegularFile(filepath.Join(paths.home, mcpConfigFile), maxConfigurationBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return importedMCP{installedImport: receipt.installedImport, skipped: receipt.Skipped}, nil
	}
	if err != nil {
		return importedMCP{}, errors.New("cannot read the worker's mcp-config.json")
	}
	servers, err := decodeMCPServers(data)
	if err != nil {
		return importedMCP{}, err
	}
	removed := false
	for _, skipped := range receipt.Skipped {
		if _, found := servers[skipped.Name]; found {
			delete(servers, skipped.Name)
			removed = true
		}
	}
	imported, err := configureMCPServers(servers, paths, access.CopilotConfig == "user")
	if err != nil {
		return importedMCP{}, err
	}
	if err := prepareMCPWorkingDirectories(servers, paths.home, paths); err != nil {
		return importedMCP{}, err
	}
	if len(imported.skipped) != 0 {
		// Record removals first. If the service stops before replacing
		// mcp-config.json, the next open finishes removing those entries.
		receipt.Skipped = append(receipt.Skipped, imported.skipped...)
		if err := writeConfigurationReceipt(paths.home, receipt); err != nil {
			return importedMCP{}, err
		}
		removed = true
	}
	if removed {
		if err := writeMCPConfiguration(paths.home, servers); err != nil {
			return importedMCP{}, err
		}
	}
	imported.installedImport, imported.skipped = receipt.installedImport, receipt.Skipped
	return imported, nil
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

func readUserConfiguration(source string, access worker.StartAccess, paths mcpImportPaths) (_ *userConfiguration, err error) {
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
	if access.CopilotConfig == "user" || len(access.MCPServers) > 0 {
		data, err := readConfigurationFile(root, mcpConfigFile, maxConfigurationBytes)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("cannot import %s: %w", mcpConfigFile, err)
		}
		if err == nil {
			config.mcp, err = decodeMCPServers(data)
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
	if err := unknownConfigurationName(access, slices.Sorted(maps.Keys(config.mcp)), skills); err != nil {
		return nil, err
	}
	if access.CopilotConfig == "user" {
		for _, name := range userConfigurationEntries {
			if _, err := root.Lstat(name); errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, fmt.Errorf("cannot inspect Copilot configuration entry %q", name)
			}
			config.entries = append(config.entries, name)
		}
	} else {
		for _, name := range access.Skills {
			config.entries = append(config.entries, filepath.Join("skills", name))
		}
		config.mcp = selectServers(config.mcp, access.MCPServers)
	}
	config.imported, err = configureMCPServers(config.mcp, paths, access.CopilotConfig == "user")
	if err != nil {
		return nil, err
	}
	return config, nil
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

func (c *userConfiguration) install(paths mcpImportPaths) error {
	// No committed receipt means an earlier import may have stopped
	// partway through publication. Remove only its known destinations.
	for _, name := range slices.Concat(userConfigurationEntries, []string{mcpConfigFile, mcpWorkingDirectories, importStageDirectory}) {
		if err := removeTree(filepath.Join(paths.home, name)); err != nil {
			return fmt.Errorf("cannot clear incomplete Copilot configuration entry %q", name)
		}
	}
	staging := filepath.Join(paths.home, importStageDirectory)
	if err := os.Mkdir(staging, 0o700); err != nil {
		return errors.New("cannot stage the worker's Copilot configuration")
	}
	defer os.RemoveAll(staging)
	if err := c.walk(staging); err != nil {
		return err
	}
	if err := writeMCPConfiguration(staging, c.mcp); err != nil {
		return err
	}
	if err := prepareMCPWorkingDirectories(c.mcp, staging, paths); err != nil {
		return err
	}
	entries, err := os.ReadDir(staging)
	if err != nil {
		return errors.New("cannot list the staged Copilot configuration")
	}
	for _, entry := range entries {
		switch entry.Name() {
		case mcpConfigFile:
			c.imported.Servers = true
		case skillsDirectory:
			c.imported.SkillFiles = true
		}
		if err := os.Rename(filepath.Join(staging, entry.Name()), filepath.Join(paths.home, entry.Name())); err != nil {
			return fmt.Errorf("cannot install Copilot configuration entry %q", entry.Name())
		}
	}
	return writeConfigurationReceipt(paths.home, configurationReceipt{installedImport: c.imported.installedImport, Skipped: c.imported.skipped})
}

func writeMCPConfiguration(home string, servers map[string]json.RawMessage) error {
	if servers == nil {
		return nil
	}
	data, err := json.Marshal(struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}{servers})
	if err != nil || replaceFile(filepath.Join(home, mcpConfigFile), data) != nil {
		return errors.New("cannot write the worker's mcp-config.json")
	}
	return nil
}

func writeConfigurationReceipt(home string, receipt configurationReceipt) error {
	data, err := json.Marshal(receipt)
	if err != nil || replaceFile(filepath.Join(home, importReceiptFile), data) != nil {
		return errors.New("cannot record the worker's Copilot configuration import")
	}
	return nil
}

// Start each server with a fresh empty directory if the import supplied
// its cwd. The service denies the entire parent to worker commands.
func prepareMCPWorkingDirectories(servers map[string]json.RawMessage, destination string, paths mcpImportPaths) error {
	for name, data := range servers {
		server, err := decodeUserMCPServer(data)
		if err != nil {
			return err
		}
		if server.URL != "" || server.Cwd != paths.serverDirectory(name) {
			continue
		}
		parent := filepath.Join(destination, mcpWorkingDirectories)
		if err := ensureDirectory(parent); err != nil {
			return errors.New("cannot prepare the private MCP working directories")
		}
		directory := filepath.Join(parent, filepath.Base(server.Cwd))
		if removeTree(directory) != nil || os.Mkdir(directory, 0o700) != nil {
			return fmt.Errorf("cannot prepare the private working directory for MCP server %q", name)
		}
	}
	return nil
}

func (c *userConfiguration) walk(staging string) error {
	left := int64(maxConfigurationBytes)
	for _, name := range c.entries {
		top, rest, _ := strings.Cut(name, string(filepath.Separator))
		if top == "copilot-instructions.md" {
			if err := visitConfigurationEntry(c.root, name, "", staging, &left, 0); err != nil {
				return err
			}
			continue
		}
		info, err := c.root.Lstat(top)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("Copilot configuration entry %q must be a directory without a link", top)
		}
		// Keep links in a skill or instruction from reaching other
		// configuration files, including through another link.
		tree, err := c.root.OpenRoot(top)
		if err != nil {
			return fmt.Errorf("cannot open Copilot configuration directory %q", top)
		}
		if rest == "" {
			rest = "."
		}
		err = visitConfigurationEntry(tree, rest, top, staging, &left, 0)
		tree.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func visitConfigurationEntry(root *os.Root, name, tree, staging string, left *int64, depth int) error {
	display := filepath.Join(tree, name)
	if depth > 32 {
		return fmt.Errorf("Copilot configuration entry %q is too deeply nested", display)
	}
	info, err := root.Lstat(name)
	if err == nil && info.Mode()&fs.ModeSymlink != 0 {
		target, linkErr := root.Readlink(name)
		if tree == "" || linkErr != nil || filepath.IsAbs(target) || !filepath.IsLocal(filepath.Join(filepath.Dir(name), target)) {
			return fmt.Errorf("Copilot configuration entry %q has a link outside its import tree", display)
		}
		info, err = root.Stat(name)
		if err != nil {
			return fmt.Errorf("Copilot configuration entry %q has an unreadable link or a link outside its import tree", display)
		}
	}
	if err != nil {
		return fmt.Errorf("cannot inspect Copilot configuration entry %q", display)
	}
	if info.IsDir() && tree != "" {
		entries, err := fs.ReadDir(root.FS(), name)
		if err != nil || staging != "" && os.MkdirAll(filepath.Join(staging, display), 0o700) != nil {
			return fmt.Errorf("cannot import Copilot configuration directory %q", display)
		}
		for _, entry := range entries {
			if err := visitConfigurationEntry(root, filepath.Join(name, entry.Name()), tree, staging, left, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := checkConfigurationFile(info, *left); err != nil {
		return fmt.Errorf("cannot import Copilot configuration file %q: %w", display, err)
	}
	if staging == "" {
		*left -= info.Size()
		return nil
	}
	data, err := readConfigurationFile(root, name, *left)
	dest := filepath.Join(staging, display)
	if err != nil || os.MkdirAll(filepath.Dir(dest), 0o700) != nil || os.WriteFile(dest, data, 0o600|info.Mode()&0o100) != nil {
		return fmt.Errorf("cannot copy Copilot configuration file %q", display)
	}
	*left -= int64(len(data))
	return nil
}

func checkConfigurationFile(info fs.FileInfo, limit int64) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	switch {
	case !info.Mode().IsRegular():
		return errors.New("expected a regular file")
	case !ok || stat.Nlink != 1:
		return errors.New("hard links are refused")
	case info.Size() > limit:
		return errors.New("configuration exceeds the size limit")
	}
	return nil
}

func readConfigurationFile(root *os.Root, name string, limit int64) ([]byte, error) {
	// mcp-config.json is at the import root, outside the trees that may
	// contain internal links. Refuse any alias for it.
	if name == mcpConfigFile {
		info, err := root.Lstat(name)
		if err != nil {
			return nil, err
		}
		if err := checkConfigurationFile(info, limit); err != nil {
			return nil, err
		}
	}
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if err := checkConfigurationFile(info, limit); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("configuration exceeds the size limit")
	}
	return data, err
}
