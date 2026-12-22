package winvm

import (
	"bytes"
	"encoding/xml"
	"strings"
	"testing"
)

// unattendDoc mirrors the parts of the answer file the tests look at.
type unattendDoc struct {
	XMLName  xml.Name `xml:"urn:schemas-microsoft-com:unattend unattend"`
	Settings []struct {
		Pass       string `xml:"pass,attr"`
		Components []struct {
			Name        string   `xml:"name,attr"`
			Arch        string   `xml:"processorArchitecture,attr"`
			DriverPaths []string `xml:"DriverPaths>PathAndCredentials>Path"`
			Disk        struct {
				Create []struct {
					Order int    `xml:"Order"`
					Type  string `xml:"Type"`
				} `xml:"CreatePartitions>CreatePartition"`
			} `xml:"DiskConfiguration>Disk"`
			Image struct {
				Key       string `xml:"InstallFrom>MetaData>Key"`
				Value     string `xml:"InstallFrom>MetaData>Value"`
				Partition int    `xml:"InstallTo>PartitionID"`
			} `xml:"ImageInstall>OSImage"`
			AcceptEula   string `xml:"UserData>AcceptEula"`
			ProductKey   string `xml:"UserData>ProductKey>Key"`
			ComputerName string `xml:"ComputerName"`
			Account      struct {
				Name     string `xml:"Name"`
				Group    string `xml:"Group"`
				Password string `xml:"Password>Value"`
			} `xml:"UserAccounts>LocalAccounts>LocalAccount"`
			AutoLogon struct {
				Enabled  string `xml:"Enabled"`
				Username string `xml:"Username"`
				Password string `xml:"Password>Value"`
			} `xml:"AutoLogon"`
			FirstLogon []string `xml:"FirstLogonCommands>SynchronousCommand>CommandLine"`
		} `xml:"component"`
	} `xml:"settings"`
}

func TestUnattendGoldenAndStructure(t *testing.T) {
	c := testConfig(t)
	out, err := renderUnattend(c)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "autounattend-win11.xml", out)

	var doc unattendDoc
	if err := xml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	var passes []string
	seen := map[string]bool{}
	for _, s := range doc.Settings {
		passes = append(passes, s.Pass)
		for _, comp := range s.Components {
			if comp.Arch != "amd64" {
				t.Errorf("%s: architecture %q", comp.Name, comp.Arch)
			}
			switch s.Pass + "/" + comp.Name {
			case "windowsPE/Microsoft-Windows-PnpCustomizationsWinPE":
				seen["drivers"] = true
				if len(comp.DriverPaths) != len(configDriveLetters)*len(setupDrivers) {
					t.Errorf("driver paths: %v", comp.DriverPaths)
				}
				if comp.DriverPaths[0] != `D:\drivers\viostor` {
					t.Errorf("first driver path: %q", comp.DriverPaths[0])
				}
			case "windowsPE/Microsoft-Windows-Setup":
				seen["setup"] = true
				var types []string
				for _, p := range comp.Disk.Create {
					types = append(types, p.Type)
				}
				// A UEFI system needs exactly this layout, and Windows
				// goes to the third partition.
				if strings.Join(types, ",") != "EFI,MSR,Primary" || comp.Image.Partition != 3 {
					t.Errorf("partitions %v, install to %d", types, comp.Image.Partition)
				}
				if comp.Image.Key != "/IMAGE/NAME" || comp.Image.Value != "Windows 11 Pro" {
					t.Errorf("image selection: %q=%q", comp.Image.Key, comp.Image.Value)
				}
				if comp.AcceptEula != "true" || comp.ProductKey != c.Guest.ProductKey {
					t.Errorf("eula %q key %q", comp.AcceptEula, comp.ProductKey)
				}
			case "specialize/Microsoft-Windows-Shell-Setup":
				seen["specialize"] = true
				if comp.ComputerName != "win11" {
					t.Errorf("computer name %q", comp.ComputerName)
				}
			case "oobeSystem/Microsoft-Windows-Shell-Setup":
				seen["oobe"] = true
				// The password contains every character XML escapes;
				// it must come back unchanged in both places.
				if comp.Account.Password != c.Guest.Password || comp.AutoLogon.Password != c.Guest.Password {
					t.Errorf("password not round-tripped: %q %q", comp.Account.Password, comp.AutoLogon.Password)
				}
				if comp.Account.Name != "galactus" || comp.Account.Group != "Administrators" || comp.AutoLogon.Username != "galactus" || comp.AutoLogon.Enabled != "true" {
					t.Errorf("account: %+v autologon: %+v", comp.Account, comp.AutoLogon)
				}
				if len(comp.FirstLogon) != 1 || !strings.Contains(comp.FirstLogon[0], `%d:\galactus\firstboot.ps1`) || !strings.Contains(comp.FirstLogon[0], `"for %d in (D E F G H I J K)`) {
					t.Errorf("first logon command: %q", comp.FirstLogon)
				}
			}
		}
	}
	if strings.Join(passes, ",") != "windowsPE,specialize,oobeSystem" {
		t.Errorf("passes: %v", passes)
	}
	for _, k := range []string{"drivers", "setup", "specialize", "oobe"} {
		if !seen[k] {
			t.Errorf("component for %s missing", k)
		}
	}
}

func TestUnattendOptionalParts(t *testing.T) {
	c := testConfig(t)
	c.Guest.ProductKey, c.Guest.ImageName, c.Guest.ImageIndex = "", "", 2
	out, err := renderUnattend(c)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("<ProductKey>")) {
		t.Error("ProductKey element present without a key: Setup would reject the empty key")
	}
	if !bytes.Contains(out, []byte("<Key>/IMAGE/INDEX</Key>")) || !bytes.Contains(out, []byte("<Value>2</Value>")) {
		t.Error("image index not selected")
	}

	c.Guest.ImageIndex = 0
	if out, err = renderUnattend(c); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("<InstallFrom>")) {
		t.Error("InstallFrom present without an image selection")
	}
	// The package must never put a key of its own into the answer file.
	if bytes.Contains(out, []byte("<Key>")) {
		t.Error("answer file contains a key the owner did not supply")
	}
}

func TestFirstBootScript(t *testing.T) {
	c := testConfig(t)
	c.Helper.ControlPlaneURL = "https://galactus.example.org/o'brien"
	out, err := renderFirstBoot(c)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "firstboot-task.ps1", out)
	s := string(out)
	if !bytes.HasPrefix(out, []byte{0xEF, 0xBB, 0xBF}) {
		t.Error("no byte order mark")
	}
	if strings.Contains(strings.ReplaceAll(s, "\r\n", ""), "\n") {
		t.Error("bare line feeds in a Windows script")
	}
	for _, want := range []string{
		`& $exe 'enrol' '--server' 'https://galactus.example.org/o''brien' '--token-file' $tokenFile '--name' 'win11'`,
		`Register-ScheduledTask -TaskName 'GalactusNode'`,
		`-Argument 'run'`,
		`Mark 'firstboot-done'`,
		`Remove-Item -Force $tokenFile`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q", want)
		}
	}
	if strings.Contains(s, "New-Service") {
		t.Error("task mode registers a service")
	}
	// The token travels in its own file, never inside the script.
	if strings.Contains(s, c.Helper.EnrolToken) {
		t.Error("script contains the enrolment token")
	}

	c.Helper.Start = HelperStartService
	c.Helper.RunArgs = []string{"run", "--state", `C:\Program Files\Galactus\state`}
	if out, err = renderFirstBoot(c); err != nil {
		t.Fatal(err)
	}
	golden(t, "firstboot-service.ps1", out)
	s = string(out)
	if !strings.Contains(s, `'run --state "C:\Program Files\Galactus\state"'`) || !strings.Contains(s, "New-Service") || strings.Contains(s, "Register-ScheduledTask") {
		t.Errorf("service mode script is wrong:\n%s", s)
	}

	c.Helper.RunArgs = []string{"run", "{token_file}"}
	if _, err := renderFirstBoot(c); err == nil {
		t.Error("{token_file} accepted in run_args")
	}
	c.Helper.RunArgs = nil
	c.Helper.EnrolArgs = []string{"--token={token_file}"}
	if _, err := renderFirstBoot(c); err == nil {
		t.Error("{token_file} accepted inside another argument")
	}
}

func TestQuoting(t *testing.T) {
	for in, want := range map[string]string{
		`run`:        `run`,
		``:           `""`,
		`a b`:        `"a b"`,
		`C:\dir\`:    `C:\dir\`,
		`C:\my dir\`: `"C:\my dir\\"`,
		`say "hi"`:   `"say \"hi\""`,
		`a\"b`:       `"a\\\"b"`,
	} {
		if got := winArgQuote(in); got != want {
			t.Errorf("winArgQuote(%q) = %s, want %s", in, got, want)
		}
	}
	if got := psQuote(`it's`); got != `'it''s'` {
		t.Errorf("psQuote: %s", got)
	}
}

func TestGeneratePassword(t *testing.T) {
	a, err := generatePassword()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := generatePassword()
	if a == b || len(a) < 20 {
		t.Errorf("weak passwords: %q %q", a, b)
	}
}
