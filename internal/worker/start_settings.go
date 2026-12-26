package worker

import "slices"

// StartPolicy is the resolved policy shared by a worker, its status and its
// runtime descriptor. The zero commit mode in an older record means auto.
type StartPolicy struct {
	AskApprovals bool       `json:"ask_approvals"`
	NoQuestions  bool       `json:"no_questions,omitempty"`
	Commit       CommitMode `json:"commit,omitempty"`
}

// StartAccess holds the resolved grants and command settings. The order and
// omission rules are part of the flat worker record and request status.
type StartAccess struct {
	ProjectOnly bool     `json:"project_only,omitempty"`
	GitHubRead  []string `json:"github_read,omitempty"`
	// ReadPaths are the resolved paths. The runtime receives the separately
	// checked ReadDirectories each time it opens.
	ReadPaths     []string `json:"read_paths,omitempty"`
	CheckCommands []string `json:"check_commands,omitempty"`
	// The service keeps the env file's path and reads its contents per command.
	EnvFile        string `json:"env_file,omitempty"`
	AllowLocalhost []int  `json:"allow_localhost,omitempty"`
	SimulatorTests bool   `json:"simulator_tests,omitempty"`
	// A nil selection uses Codex's configuration; an empty selection disables all servers.
	MCPServers    []string `json:"mcp_servers,omitzero"`
	Skills        []string `json:"skills,omitzero"`
	CopilotConfig string   `json:"copilot_config,omitempty"`
}

func (a StartAccess) Clone() StartAccess {
	a.GitHubRead = slices.Clone(a.GitHubRead)
	a.ReadPaths = slices.Clone(a.ReadPaths)
	a.CheckCommands = slices.Clone(a.CheckCommands)
	a.AllowLocalhost = slices.Clone(a.AllowLocalhost)
	a.MCPServers = slices.Clone(a.MCPServers)
	a.Skills = slices.Clone(a.Skills)
	return a
}
