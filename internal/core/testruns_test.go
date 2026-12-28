package core

import "testing"

func TestTestCommand(t *testing.T) {
	for _, c := range []struct {
		argv []string
		sub  string
		want string // "" when it runs no tests
	}{
		{[]string{"go", "test", "./..."}, "", "go test ./..."},
		{[]string{"sh", "-c", "cd web &&  npm run test:e2e -- --headed"}, "", "cd web && npm run test:e2e -- --headed"},
		{[]string{"nix", "develop", "-c", "cargo", "nextest", "run"}, "", "nix develop -c cargo nextest run"},
		{[]string{"npx", "playwright", "test"}, "web", "cd web && npx playwright test"},
		{[]string{"node", "scripts/browser-tests.mjs"}, "", "node scripts/browser-tests.mjs"},
		{[]string{"nix", "shell", "nixpkgs#nodejs", "-c", "node", "--test", "a.mjs"}, "", "nix shell nixpkgs#nodejs -c node --test a.mjs"},
		{[]string{"nix", "flake", "check"}, "", "nix flake check"},
		{[]string{"just", "check"}, "", "just check"},
		{[]string{"python3", "-m", "pytest", "-q"}, "", "python3 -m pytest -q"},
		{[]string{"go", "build", "./..."}, "", ""},
		{[]string{"go", "vet", "./test/..."}, "", ""},
		{[]string{"npm", "run", "dev"}, "", ""},
		{[]string{"sh", "-c", "cat run-tests.sh | head"}, "", ""},
		{[]string{"node", "checkout.js"}, "", ""},
		{[]string{"tar", "c", "test-results"}, "", ""},
		{nil, "", ""},
	} {
		got, ok := TestCommand(c.argv, c.sub)
		if ok != (c.want != "") || ok && got != c.want {
			t.Errorf("%q in %q: %q, %v; want %q", c.argv, c.sub, got, ok, c.want)
		}
	}
}
