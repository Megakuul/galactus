package backup

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// FromConfig reads the repository that the configuration names. The files are
// read on every use, so a rotated password needs no restart.
func FromConfig(b config.Backup) (core.BackupRepository, error) {
	r := core.BackupRepository{Repository: resticAddress(b.Repository), Schedule: b.Schedule, Enabled: true}
	if b.PasswordFile == "" {
		return r, errors.New("no backup password file is configured (backup_production.password_file)")
	}
	h := sha256.New()
	fmt.Fprintf(h, "%q %q", r.Repository, b.Schedule)
	for _, f := range []string{b.PasswordFile, b.EnvFile} {
		// Not what is in it: the version is stored.
		if fi, err := os.Stat(f); err == nil {
			fmt.Fprintf(h, " %d", fi.ModTime().UnixNano())
		}
	}
	r.Version = hex.EncodeToString(h.Sum(nil))
	pw, err := config.Secret(b.PasswordFile)
	if err != nil {
		return r, fmt.Errorf("backup password file cannot be read: %v", cause(err))
	}
	if pw == "" {
		return r, errors.New("the backup password file is empty")
	}
	r.Password = pw
	if b.EnvFile != "" {
		data, err := os.ReadFile(b.EnvFile)
		if err != nil {
			return r, fmt.Errorf("backup credential file cannot be read: %v", cause(err))
		}
		if r.Env, err = parseEnvFile(data); err != nil {
			return r, err
		}
	}
	return r, nil
}

var envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// parseEnvFile reads KEY=VALUE lines. Errors name the line, never its
// content: the values are credentials.
func parseEnvFile(data []byte) ([][2]string, error) {
	var env [][2]string
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || !envKeyRE.MatchString(k) {
			return nil, fmt.Errorf("backup credential file, line %d: expected KEY=VALUE", n)
		}
		if strings.HasPrefix(k, "RESTIC_REPOSITORY") || strings.HasPrefix(k, "RESTIC_PASSWORD") {
			return nil, fmt.Errorf("backup credential file, line %d: %s is set through repository and password_file", n, k)
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		env = append(env, [2]string{k, v})
	}
	return env, sc.Err()
}

// cause strips the file path from an os error.
func cause(err error) error {
	if u := errors.Unwrap(err); u != nil {
		return u
	}
	return err
}
