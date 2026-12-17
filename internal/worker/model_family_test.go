package worker

import (
	"slices"
	"testing"
)

func TestFamilyModelsMatchesFamilyWithoutVersion(t *testing.T) {
	catalog := []string{"github-copilot/gpt-6.3-astra", "gpt-6.2-astra", "gpt-6.2-sol", "my-astra-model"}
	if got := FamilyModels("astra", catalog); !slices.Equal(got, []string{"github-copilot/gpt-6.3-astra", "gpt-6.2-astra"}) {
		t.Errorf("astra matched %v", got)
	}
	for _, name := range []string{"", "gpt-6.2-astra", "github-copilot/astra", "nothing"} {
		if got := FamilyModels(name, catalog); got != nil {
			t.Errorf("%q matched %v, want nothing", name, got)
		}
	}
}
