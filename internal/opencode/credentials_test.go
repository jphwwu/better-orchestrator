package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWritingEnvironmentExcludesProviderKeys(t *testing.T) {
	command := &exec.Cmd{
		Dir: t.TempDir(),
		Env: []string{"PATH=/usr/bin", "CUSTOM_PROVIDER_KEY=selected", "OTHER_PROVIDER_TOKEN=unrelated", "JDK_HOME=/fixture", "GOPROXY=unrelated",
			"OPENCODE_CONFIG_CONTENT=raw-config", "OPENCODE_CONFIG=raw-path", "LC_SECRET=unrelated"},
	}

	environment := strings.Join(scopedWorkerEnvironment(command, "scoped-config", "private.db", workerEnvironmentScope{key: "CUSTOM_PROVIDER_KEY"}), "\n")

	if strings.Contains(environment, "CUSTOM_PROVIDER_KEY=") || !strings.Contains(environment, "OPENCODE_CONFIG_CONTENT=scoped-config") {
		t.Fatal("the worker received the selected provider key or lost its scoped config")
	}
	if !strings.Contains(environment, "JDK_HOME=/fixture") {
		t.Fatal("the worker lost its toolchain directory")
	}
	if strings.Contains(environment, "unrelated") || strings.Contains(environment, "raw-") {
		t.Fatal("the worker environment included unscoped values")
	}
}

func TestWritingEnvironmentKeepsProxySettings(t *testing.T) {
	proxies := []string{"HTTP_PROXY=http://proxy.fixture:3128", "HTTPS_PROXY=http://proxy.fixture:3129",
		"NO_PROXY=127.0.0.1", "http_proxy=http://proxy.fixture:3130", "https_proxy=http://proxy.fixture:3131", "no_proxy=localhost"}
	command := &exec.Cmd{Dir: t.TempDir(), Env: append([]string{"PATH=/usr/bin"}, proxies...)}

	environment := scopedWorkerEnvironment(command, "config", "private.db", workerEnvironmentScope{})

	for _, entry := range proxies {
		if !slices.Contains(environment, entry) {
			t.Errorf("the worker environment lost %s", entry)
		}
	}
}

func TestWritingEnvironmentScopesCloudSDKCredentials(t *testing.T) {
	synthetic := []string{
		"AWS_ACCESS_KEY_ID=synthetic", "AWS_SECRET_ACCESS_KEY=synthetic", "AWS_SESSION_TOKEN=synthetic",
		"AWS_REGION=fixture", "AWS_CONFIG_FILE=/fixture/aws-config", "AWS_SHARED_CREDENTIALS_FILE=/fixture/credentials",
		"GOOGLE_APPLICATION_CREDENTIALS=/fixture/adc.json", "GOOGLE_CLOUD_PROJECT=fixture", "GOOGLE_VERTEX_LOCATION=fixture",
		"GOOGLE_VERTEX_API_KEY=synthetic", "CLOUDSDK_CONFIG=/fixture/gcloud",
		"AZURE_CONFIG_DIR=/fixture/azure", "AZURE_RESOURCE_NAME=fixture", "AZURE_CLIENT_SECRET=synthetic",
		"OPENAI_API_KEY=synthetic", "AWS_OTHER_SECRET=synthetic", "GOOGLE_OTHER_SECRET=synthetic",
	}
	testCases := []struct {
		name  string
		scope workerEnvironmentScope
		extra string
		want  []string
	}{
		{
			name:  "Bedrock session credentials",
			scope: workerEnvironmentScope{sdkProvider: "amazon-bedrock"},
			want:  []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_REGION"},
		},
		{
			name:  "Bedrock named profile",
			scope: workerEnvironmentScope{sdkProvider: "amazon-bedrock"},
			extra: "AWS_PROFILE=fixture",
			want:  []string{"AWS_REGION", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE", "AWS_PROFILE"},
		},
		{
			name:  "Bedrock saved AWS profile",
			scope: workerEnvironmentScope{sdkProvider: "amazon-bedrock", storedMethod: "external"},
			extra: "AWS_PROFILE=unrelated",
			want:  []string{"AWS_REGION", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"},
		},
		{
			name:  "Bedrock configured profile",
			scope: workerEnvironmentScope{sdkProvider: "amazon-bedrock", hasBedrockProfile: true},
			extra: "AWS_PROFILE=unrelated",
			want:  []string{"AWS_REGION", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"},
		},
		{
			name:  "Vertex application default credentials",
			scope: workerEnvironmentScope{sdkProvider: "google-vertex"},
			want:  []string{"GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CLOUD_PROJECT", "GOOGLE_VERTEX_LOCATION", "CLOUDSDK_CONFIG"},
		},
		{
			name:  "Vertex selected API key",
			scope: workerEnvironmentScope{sdkProvider: "google-vertex", key: "GOOGLE_VERTEX_API_KEY"},
			want:  []string{"GOOGLE_CLOUD_PROJECT", "GOOGLE_VERTEX_LOCATION", "GOOGLE_VERTEX_API_KEY"},
		},
		{
			name:  "Azure CLI credentials",
			scope: workerEnvironmentScope{sdkProvider: "azure", storedMethod: "external"},
			want:  []string{"AZURE_CONFIG_DIR", "AZURE_RESOURCE_NAME"},
		},
		{
			name:  "unrelated provider",
			scope: workerEnvironmentScope{key: "OPENAI_API_KEY"},
		},
	}
	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			inherited := slices.Clone(synthetic)
			if test.extra != "" {
				inherited = append(inherited, test.extra)
			}

			command := &exec.Cmd{Dir: t.TempDir(), Env: inherited}
			var passed []string
			for _, entry := range scopedWorkerEnvironment(command, "config", "private.db", test.scope) {
				name, _, _ := strings.Cut(entry, "=")
				if !strings.HasPrefix(name, "OPENCODE_") {
					passed = append(passed, name)
				}
			}

			// These fixed worker settings are installed after the provider keys
			// have been selected. Any other variable is still unexpected.
			want := append(slices.Clone(test.want), "GIT_CONFIG_PARAMETERS", "GIT_NO_LAZY_FETCH", "GIT_PAGER",
				"TMPDIR", "GOTMPDIR", "GOCACHE", "xcrun_nocache")
			if !slices.Equal(passed, want) {
				t.Fatalf("worker received %v, want %v", passed, want)
			}
		})
	}
}

func TestWritingEnvironmentUsesCanonicalCloudProvider(t *testing.T) {
	definitions := map[string]map[string]json.RawMessage{
		"vertex-alias": {"canonical": json.RawMessage(`"google-vertex"`)},
		"unrelated":    {"canonical": json.RawMessage(`"openai"`)},
	}
	if actual := sdkEnvironmentProvider("vertex-alias", definitions); actual != "google-vertex" {
		t.Fatalf("canonical SDK provider = %q, want google-vertex", actual)
	}
	if actual := sdkEnvironmentProvider("unrelated", definitions); actual != "" {
		t.Fatalf("unrelated SDK provider = %q", actual)
	}
}

func TestWritingEnvironmentRecognizesConfiguredBedrockProfile(t *testing.T) {
	definitions := map[string]map[string]json.RawMessage{
		"bedrock-alias": {"models": json.RawMessage(`{"fixture":{"settings":{"profile":"selected"}}}`)},
	}
	selection := modelSelection{ProviderID: "bedrock-alias", Model: "fixture"}
	if !hasConfiguredBedrockProfile(definitions, selection) {
		t.Fatal("the selected model's configured profile was not recognized")
	}
}

func TestWritingModelPrefersExplicitModelAndOtherwiseUsesConfiguredDefault(t *testing.T) {
	sources := []openCodeConfigSource{
		{Info: map[string]json.RawMessage{"model": json.RawMessage(`{"providerID":"first","model":"test"}`)}},
		{Info: map[string]json.RawMessage{"model": json.RawMessage(`{"providerID":"configured","model":"default"}`)}},
	}

	configured, err := writingModel(context.Background(), "", sources, nil, "", nil)
	if err != nil || configured.ProviderID != "configured" || configured.Model != "default" {
		t.Fatalf("latest configured model selection = %+v, %v", configured, err)
	}

	explicit, err := writingModel(context.Background(), "explicit/chosen", sources, nil, "", nil)
	if err != nil || explicit.ProviderID != "explicit" || explicit.Model != "chosen" {
		t.Fatalf("explicit model selection = %+v, %v", explicit, err)
	}
}

func TestWritingProviderScopePreservesConfiguredDenials(t *testing.T) {
	sources := []openCodeConfigSource{
		{Info: map[string]json.RawMessage{"policies": json.RawMessage(`[
			{"action":"provider.use","resource":"test-?*","effect":"deny"}
		]`)}},
		{Info: map[string]json.RawMessage{"policies": json.RawMessage(`[
			{"action":"provider.use","resource":"test-provider","effect":"allow"}
		]`)}},
	}
	if _, err := scopedProviderPolicies(sources, "test-provider"); err == nil {
		t.Fatal("a lower-priority provider rule lifted the configured denial")
	}
}

func TestOpenCodeProfileCleanupOnOwnerDeath(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the OpenCode process guard runs on macOS")
	}

	const childDirectory = "BETTER_ORCHESTRATOR_TEST_PRIVATE_RUNTIME"
	if directory := os.Getenv(childDirectory); directory != "" {
		cleanup, err := guardRuntimeDirectory(filepath.SplitList(directory)...)
		if err != nil {
			t.Fatal(err)
		}

		defer cleanup()
		fmt.Println("cleanup-armed")
		time.Sleep(30 * time.Second)
		return
	}

	directory := filepath.Join(t.TempDir(), "synthetic-credential-profile")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "credential"), []byte("synthetic-token"), 0600); err != nil {
		t.Fatal(err)
	}
	// The host sandbox's directories go with the runtime directory.
	host := filepath.Join(t.TempDir(), "host-sandbox")
	if err := os.Mkdir(host, 0700); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestOpenCodeProfileCleanupOnOwnerDeath$")
	command.Env = append(os.Environ(), childDirectory+"="+directory+string(filepath.ListSeparator)+host)
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	initialize := bufio.NewScanner(output)
	if !initialize.Scan() || initialize.Text() != "cleanup-armed" {
		_ = command.Process.Kill()
		_ = command.Wait()
		t.Fatal("the child did not arm its cleanup guard")
	}

	if err := command.Process.Kill(); err != nil {
		_ = command.Wait()
		t.Fatal(err)
	}
	_ = command.Wait()

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, profileErr := os.Stat(directory)
		_, hostErr := os.Stat(host)
		if errors.Is(profileErr, os.ErrNotExist) && errors.Is(hostErr, os.ErrNotExist) {
			return
		}

		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("the guard left the worker's synthetic credential profile on disk")
		}
	}
}

func TestScopedEnvironmentAppliesGitAndCachePolicy(t *testing.T) {
	t.Setenv("GIT_CONFIG_PARAMETERS", "'test.private=unrelated'")
	cmd := &exec.Cmd{Dir: t.TempDir()}
	env := scopedWorkerEnvironment(cmd, "config", "db", workerEnvironmentScope{})
	if !slices.Contains(env, "GIT_NO_LAZY_FETCH=1") || !slices.Contains(env, "GOCACHE="+filepath.Join(cmd.Dir, "go-build")) || !strings.Contains(strings.Join(env, "\n"), "core.hooksPath=/dev/null") || strings.Contains(strings.Join(env, "\n"), "test.private") {
		t.Error("credential scoping must install the worker Git policy and private cache")
	}
}
