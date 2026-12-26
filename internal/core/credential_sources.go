package core

// CredentialSources tells a reader of request status or a diagnosis which
// credential values the service's filtering could know, before they share it.
//
// It is derived from the worker's start settings alone. Building it reads no
// credential store and no configuration file, so a source the runtime reads
// itself is named as a limit, never looked at to see what it holds.
type CredentialSources struct {
	// ServiceSupplied are the sources whose values the service passed to the
	// runtime or received while it started it. It filters those it recognizes.
	ServiceSupplied []string `json:"service_supplied"`
	// RuntimeLoaded are the sources the runtime reads itself. The service does
	// not know their values.
	RuntimeLoaded []string `json:"runtime_loaded"`
	Notice        string   `json:"notice"`
}

const (
	credentialSourcesNotice = "Check before sharing. Filtering is best effort: it covers recognized values from service_supplied. " +
		"The service does not know the values under runtime_loaded, so they can appear unfiltered. " +
		"An entry does not say that a credential exists there, and the list may be incomplete."
	unreportedCredentialSourcesNotice = "Check before sharing. The running service did not report which credential sources it filters, " +
		"so treat every source as unchecked. Update the service to see them."

	environmentSource = "recognized credentials in the environment the service passed to the runtime"
)

// UnreportedCredentialSources stands for the answer of an older service, which
// says nothing about its sources: none of them may be taken as covered.
func UnreportedCredentialSources() *CredentialSources {
	return &CredentialSources{
		ServiceSupplied: []string{},
		RuntimeLoaded:   []string{"unknown: the running service did not report them"},
		Notice:          unreportedCredentialSourcesNotice,
	}
}

func credentialSources(status RequestWorkerStatus) *CredentialSources {
	sources := &CredentialSources{ServiceSupplied: []string{environmentSource}, Notice: credentialSourcesNotice}
	supplied := func(source string) { sources.ServiceSupplied = append(sources.ServiceSupplied, source) }
	loaded := func(source ...string) { sources.RuntimeLoaded = append(sources.RuntimeLoaded, source...) }

	if status.EnvFile != "" {
		supplied("env_file values, masked in command output")
	}

	switch status.Runtime.orDefault() {
	case RuntimeCodex:
		loaded("Codex's sign-in (auth.json or the system keychain), including tokens it refreshes",
			"credentials in Codex's own configuration files, such as model provider tokens")
		switch {
		case status.MCPServers == nil:
			loaded("MCP servers: unknown. Without an mcp_servers selection, servers Codex enables by default " +
				"(configured, plugin or codex_apps) may be active with credentials the service did not receive")
		case len(status.MCPServers) > 0:
			supplied("literal url, args, env and http_headers values of selected MCP servers in the Codex configuration")
			loaded("MCP servers: unknown for a selected plugin server or codex_apps, and for credentials a selected server loads itself")
		}
	case RuntimeOpenCode:
		supplied("recognized credentials in inline configuration (OPENCODE_CONFIG_CONTENT)")
		if status.Role == writing {
			supplied("the stored account of the selected provider, when the service copies one into the worker's private profile")
			loaded("tokens OpenCode refreshes itself",
				"credentials a provider SDK or a file reference in the configuration loads, such as cloud credential files")
		} else {
			loaded("OpenCode's own credential store (auth.json or its database)",
				"OpenCode's configuration files and the files any configuration references, including inline configuration",
				"credentials a provider SDK loads, such as cloud credential files")
		}
	case RuntimeClaudeCode:
		loaded("Claude Code's own sign-in, settings and whatever they load, such as MCP servers")
	case RuntimeCopilot:
		supplied("url, args, env and headers values of MCP servers the service imported into the worker's configuration")
		loaded("Copilot CLI's own sign-in and anything it loads itself")
	default:
		sources.ServiceSupplied = []string{}
		loaded("unknown: this service does not describe the runtime's sources")
	}

	return sources
}
