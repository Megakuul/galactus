package winvm

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/base32"
	"encoding/xml"
	"fmt"
	"strings"
	"text/template"
)

//go:embed templates/autounattend.xml.tmpl templates/firstboot.ps1.tmpl
var templateFS embed.FS

// configLabel is the volume label of the config drive.
const configLabel = "GALACTUS"

// serialMarker prefixes every line the first-boot script writes to COM1.
const serialMarker = "GALACTUS-WINVM"

// Drive letters the config drive can end up on. Setup assigns letters in
// its own order and an answer file cannot refer to a volume label, so the
// driver search paths and the first-logon command try all of them.
var configDriveLetters = []string{"D", "E", "F", "G", "H", "I", "J", "K"}

// Drivers Windows Setup needs before it can see the disk and the network.
var setupDrivers = []string{"viostor", "NetKVM"}

// Drivers copied to the config drive; the ones beyond setupDrivers are
// installed by the first-boot script.
var guestDrivers = []string{"viostor", "NetKVM", "Balloon", "vioserial", "viorng"}

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"xml": xmlEscape,
	"inc": func(i int) int { return i + 1 },
}).ParseFS(templateFS, "templates/*.tmpl"))

func xmlEscape(s string) (string, error) {
	var b bytes.Buffer
	if err := xml.EscapeText(&b, []byte(s)); err != nil {
		return "", err
	}
	return b.String(), nil
}

// renderUnattend produces autounattend.xml for Windows Setup.
func renderUnattend(c Config) ([]byte, error) {
	g := c.Guest
	data := struct {
		Guest
		DriverPaths          []string
		ImageKey, ImageValue string
		FirstLogonCommand    string
	}{Guest: g}

	for _, l := range configDriveLetters {
		for _, d := range setupDrivers {
			data.DriverPaths = append(data.DriverPaths, l+`:\drivers\`+d)
		}
	}
	switch {
	case g.ImageName != "":
		data.ImageKey, data.ImageValue = "/IMAGE/NAME", g.ImageName
	case g.ImageIndex != 0:
		data.ImageKey, data.ImageValue = "/IMAGE/INDEX", fmt.Sprint(g.ImageIndex)
	}
	data.FirstLogonCommand = `cmd.exe /c "for %d in (` + strings.Join(configDriveLetters, " ") +
		`) do if exist %d:\galactus\firstboot.ps1 powershell.exe -NoProfile -ExecutionPolicy Bypass -File %d:\galactus\firstboot.ps1"`

	var b bytes.Buffer
	if err := templates.ExecuteTemplate(&b, "autounattend.xml.tmpl", data); err != nil {
		return nil, fmt.Errorf("render autounattend.xml: %w", err)
	}
	// A broken answer file makes Setup stop with a dialog nobody sees.
	if err := xml.Unmarshal(b.Bytes(), new(struct{})); err != nil {
		return nil, fmt.Errorf("generated autounattend.xml is not well-formed: %w", err)
	}
	return b.Bytes(), nil
}

// renderFirstBoot produces the PowerShell script that installs and enrols
// the helper at the first logon.
func renderFirstBoot(c Config) ([]byte, error) {
	h := c.Helper
	subst := func(arg string) string {
		arg = strings.ReplaceAll(arg, "{server}", h.ControlPlaneURL)
		return strings.ReplaceAll(arg, "{name}", h.NodeName)
	}

	var enrol []string
	for _, a := range h.EnrolArgs {
		if a == "{token_file}" {
			enrol = append(enrol, "$tokenFile")
			continue
		}
		if strings.Contains(a, "{token_file}") {
			return nil, fmt.Errorf("helper.enrol_args: {token_file} must be an argument of its own, got %q", a)
		}
		enrol = append(enrol, psQuote(subst(a)))
	}
	var run []string
	for _, a := range h.RunArgs {
		if strings.Contains(a, "{token_file}") {
			return nil, fmt.Errorf("helper.run_args: {token_file} is only available while enrolling")
		}
		run = append(run, winArgQuote(subst(a)))
	}

	data := struct {
		Marker, EnrolArgs, RunArgsQuoted, Start string
	}{serialMarker, strings.Join(enrol, " "), psQuote(strings.Join(run, " ")), h.Start}

	var b bytes.Buffer
	if err := templates.ExecuteTemplate(&b, "firstboot.ps1.tmpl", data); err != nil {
		return nil, fmt.Errorf("render firstboot.ps1: %w", err)
	}
	// Windows PowerShell 5 reads scripts without a byte order mark in the
	// ANSI code page; the mark makes non-ASCII names survive.
	out := append([]byte{0xEF, 0xBB, 0xBF}, bytes.ReplaceAll(b.Bytes(), []byte("\n"), []byte("\r\n"))...)
	return out, nil
}

// psQuote renders s as a PowerShell single-quoted literal, in which nothing
// but the quote itself is special.
func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// winArgQuote quotes one argument the way CommandLineToArgvW splits them.
func winArgQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for _, r := range s {
		switch r {
		case '\\':
			slashes++
		case '"':
			b.WriteString(strings.Repeat(`\`, slashes*2+1))
			slashes = 0
			b.WriteRune(r)
			continue
		default:
			b.WriteString(strings.Repeat(`\`, slashes))
			slashes = 0
			b.WriteRune(r)
			continue
		}
	}
	b.WriteString(strings.Repeat(`\`, slashes*2))
	b.WriteByte('"')
	return b.String()
}

// generatePassword returns a password for the guest's local account that
// satisfies the Windows Server complexity policy (upper, lower, digit).
func generatePassword() (string, error) {
	var raw [15]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "Gx7-" + strings.ToLower(base32.StdEncoding.EncodeToString(raw[:])), nil
}
