package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func FuzzLoad(f *testing.F) {
	def, _ := json.Marshal(Default())
	for _, s := range []string{"", "{}", "null", "[]", `{"data_dir":1}`, `{"discord":{"token_file":"/x"}}`, `{"agents":{"claude":null}}`,
		`{"sandbox":{"memory_max":-1}}`, `{"sandbox":{"memory_max":1e30}}`, `{"sandbox":{"cpu_quota":"NaN"}}`, string(def),
		`{"data_dir":"a","data_dir":"b"}`, "\xef\xbb\xbf{}", `{"Data_Dir":"case"}`, strings.Repeat("[", 10000)} {
		f.Add([]byte(s))
	}
	dir := f.TempDir()
	f.Fuzz(func(t *testing.T, data []byte) {
		p := filepath.Join(dir, "c.json")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if err != nil {
			if !strings.Contains(err.Error(), p) {
				t.Fatalf("error does not name the file: %v", err)
			}
			return
		}
		// A loaded config survives a round trip through its own format.
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatalf("loaded config does not marshal: %v", err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		c2, err := Load(p)
		if err != nil || !reflect.DeepEqual(c, c2) {
			t.Fatalf("round trip changed the config: %v\n%+v\n%+v", err, c, c2)
		}
	})
}

func TestLoadDefaultsSurvive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	for _, s := range []string{"{}", "null", " "} {
		os.WriteFile(p, []byte(s), 0o600)
		c, err := Load(p)
		if s == " " {
			if err == nil {
				t.Fatalf("blank file accepted")
			}
			continue
		}
		want := Default() // but for the limits, which are those of this machine
		want.Sandbox.CPUQuota, want.Sandbox.MemoryMax = c.Sandbox.CPUQuota, c.Sandbox.MemoryMax
		if err != nil || !reflect.DeepEqual(c, want) {
			t.Fatalf("Load(%q) = %+v, %v; want the defaults", s, c, err)
		}
	}
}

// Secret drops trailing CR and LF and nothing else.
func FuzzSecret(f *testing.F) {
	for _, s := range []string{"", "tok", "tok\n", "tok\r\n", "tok\n\n\r\n", " tok \n", "\n", "\xef\xbb\xbftok\n", "a\nb\n", "tok\x00"} {
		f.Add([]byte(s))
	}
	dir := f.TempDir()
	f.Fuzz(func(t *testing.T, data []byte) {
		p := filepath.Join(dir, "secret")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := Secret(p)
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.TrimRight(string(data), "\r\n"); got != want {
			t.Fatalf("Secret(%q) = %q, want %q", data, got, want)
		}
	})
	if v, err := Secret(""); v != "" || err != nil {
		f.Fatalf("Secret(\"\") = %q, %v", v, err)
	}
}
