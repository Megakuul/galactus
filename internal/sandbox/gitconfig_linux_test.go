package sandbox

import (
	"slices"
	"testing"
)

func TestAddGitConfig(t *testing.T) {
	env := addGitConfig([]string{"A=1"}, "http.proxy", "p")
	if want := []string{"A=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.proxy", "GIT_CONFIG_VALUE_0=p"}; !slices.Equal(env, want) {
		t.Errorf("first setting: %q", env)
	}
	env = addGitConfig([]string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=/x"}, "http.proxy", "p")
	if want := []string{"GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=/x", "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_1=http.proxy", "GIT_CONFIG_VALUE_1=p"}; !slices.Equal(env, want) {
		t.Errorf("second setting: %q", env)
	}
}
