package core

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func files(names ...string) func(string) (bool, error) {
	return func(f string) (bool, error) {
		for _, n := range names {
			if n == f {
				return true, nil
			}
		}
		return false, nil
	}
}

func names(list []ProjectCheck) string {
	var out []string
	for _, c := range list {
		if c.Applies {
			out = append(out, c.Name+"="+c.Run)
		}
	}
	return strings.Join(out, "; ")
}

// The example the owner approved.
func TestMergeChecks(t *testing.T) {
	shared, err := SharedChecks(nil, json.RawMessage(`{
		"go-test": {"if": "go.mod", "run": "go test ./..."},
		"web": {"if": "package.json", "run": "npm ci && npm test"},
		"build": {"if": "flake.nix", "run": "nix build"}}`))
	if err != nil {
		t.Fatal(err)
	}
	own := `{"go-test": {"run": "just test"}, "build": false, "lint": {"run": "golangci-lint run"}}`
	for _, c := range []struct{ own, want string }{
		{own, "go-test=just test; lint=golangci-lint run"},
		{"", "build=nix build; go-test=go test ./..."},
		{`{"go-test": {"if": "none"}, "build": true}`, "build=nix build"},
		{`{"other": false}`, "build=nix build; go-test=go test ./..."},
	} {
		got, err := MergeChecks(shared, json.RawMessage(c.own), files("go.mod", "flake.nix"))
		if err != nil || names(got) != c.want {
			t.Errorf("%s: %q, %v; want %q", c.own, names(got), err, c.want)
		}
	}
	if got, _ := MergeChecks(shared, json.RawMessage(own), files("package.json")); names(got) != "go-test=just test; lint=golangci-lint run; web=npm ci && npm test" {
		t.Error(names(got))
	}
	// The repository of the global configuration goes before the console.
	got, err := SharedChecks([]DeliveryCheck{{Name: "a", Run: "one"}, {Name: "b", Run: "two"}, {Name: "c", Run: "three"}}, json.RawMessage(`{"a": {"run": "uno"}, "b": false}`))
	if want := []DeliveryCheck{{Name: "a", Run: "uno"}, {Name: "c", Run: "three"}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestBadChecks(t *testing.T) {
	for _, raw := range []string{`[]`, `{"a": 1}`, `{"a": null}`, `{"a": {}}`, `{"a": {"run": ""}}`, `{"a": {"run": "x", "when": "y"}}`, `{"a b": {"run": "x"}}`,
		`{"a": {"run": "x", "if": "../y"}}`, `{"a": {"run": "x", "if": "/etc"}}`, `{"a": {"run": "x", "os": "beos"}}`, `{"a": true}`} {
		if got, err := MergeChecks(nil, json.RawMessage(raw), files()); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %+v, %v", raw, got, err)
		}
	}
	if _, err := ValidChecks([]DeliveryCheck{{Name: "a", Run: "x"}, {Name: "a", Run: "y"}}); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
}

func TestChangedChecks(t *testing.T) {
	c := func(name, run string, off, applies bool) ProjectCheck {
		return ProjectCheck{DeliveryCheck: DeliveryCheck{Name: name, Run: run, If: "f"}, Off: off, Applies: applies}
	}
	got := ChangedChecks([]ProjectCheck{c("a", "x", false, true), c("b", "x", false, true), c("c", "x", false, true), c("d", "x", false, true), c("e", "x", false, true)},
		[]ProjectCheck{c("a", "x", true, false), c("b", "true", false, true), c("c", "x", false, false), c("d", "x", false, true), c("n", "x", false, true)})
	want := []string{"a is switched off", `b runs "true" instead of "x"`, "c does not run any more, because f is gone", "n is new", "e is gone"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
}
