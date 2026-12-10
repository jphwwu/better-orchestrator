package opencode

import "testing"

func TestSupportedVersionAcceptsTheCheckedReleases(t *testing.T) {
	for _, output := range []string{"opencode v2.4.1", "opencode v2.4.6\n", "2.4.12", "opencode v2.5.0", "opencode v2.5.1"} {
		if err := supportedVersion(output); err != nil {
			t.Errorf("supportedVersion(%q) = %v, want nil", output, err)
		}
	}
}

func TestSupportedVersionRejectsOtherReleases(t *testing.T) {
	for _, output := range []string{"opencode v2.4.0", "opencode v2.3.2", "opencode v2.6.0", "opencode v3.0.0", "opencode v2.5", "opencode v2.5.x", "garbage", ""} {
		if err := supportedVersion(output); err == nil {
			t.Errorf("supportedVersion(%q) = nil, want an error", output)
		}
	}
}
