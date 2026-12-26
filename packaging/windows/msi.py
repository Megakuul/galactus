#!/usr/bin/env python3
"""Build the Windows installer package around a galactus-node.exe.

    packaging/windows/msi.py EXE OUT.msi [COMMIT [UNIX-TIME]]

Needs wixl and msibuild (msitools). wixl makes the package from node.wxs; it
knows neither custom actions that run a program from the package nor usable
dialogs, so those tables are written here and imported.

The package brings no logic of its own: it runs `setup` and `service uninstall`
of the program it carries, so that a machine ends up the same whether the .exe
or the .msi was used and each can update what the other installed.
"""
import os
import subprocess
import sys
import tempfile
import time

LOG = r"[ProgramFiles64Folder]Galactus\setup.log"

# Custom action types: a program from the Binary table (2), run while files are
# changed (1024) as the system (2048), its command line kept out of logs (8192).
RUN = 2 + 1024 + 2048
ACTIONS = [
    ("NewerInstalled", 19, "", "A newer version of this installer was used on this computer already. The helper updates itself, so nothing has to be installed."),
    ("SetupEnrol", RUN + 8192, "Helper", 'setup --unattended --url "[URL]" --token "[TOKEN]"'),
    ("SetupAgain", RUN, "Helper", "setup --unattended"),
    ("Remove", RUN, "Helper", "service uninstall --unattended"),
    # The icon belongs to the person at the desktop (34: a command line, 192:
    # neither waited for nor a reason to fail); later it starts at every logon.
    ("ShowIcon", 34 + 192, "TARGETDIR", r'"[ProgramFiles64Folder]Galactus\galactus-node-tray.exe"'),
]
ENROLS = "URL AND TOKEN"
EXECUTE = [
    ("FindRelatedProducts", "", 25),
    ("NewerInstalled", "WIX_DOWNGRADE_DETECTED", 30),
    ("AppSearch", "", 50),
    ("LaunchConditions", "", 100),
    ("ValidateProductID", "", 700),
    ("CostInitialize", "", 800),
    ("FileCost", "", 900),
    ("CostFinalize", "", 1000),
    ("MigrateFeatureStates", "", 1200),
    ("InstallValidate", "", 1400),
    ("InstallInitialize", "", 1500),
    ("RemoveExistingProducts", "", 1510),
    ("ProcessComponents", "", 1600),
    ("UnpublishFeatures", "", 1800),
    # Not when a newer package replaces this one: its setup updates in place.
    ("Remove", 'REMOVE="ALL" AND NOT UPGRADINGPRODUCTCODE', 1900),
    ("RemoveRegistryValues", "", 2600),
    ("WriteRegistryValues", "", 5000),
    ("SetupEnrol", f"NOT REMOVE AND {ENROLS}", 5001),
    ("SetupAgain", f"NOT REMOVE AND NOT ({ENROLS})", 5002),
    ("RegisterUser", "", 6000),
    ("RegisterProduct", "", 6100),
    ("PublishFeatures", "", 6300),
    ("PublishProduct", "", 6400),
    ("InstallFinalize", "", 6600),
    ("ShowIcon", "NOT REMOVE AND UILevel > 2", 6700),
]
UI = [(a, c, n) for a, c, n in EXECUTE if n < 1400] + [
    ("StartDlg", "NOT Installed", 1230),
    ("InstalledDlg", "Installed AND NOT REMOVE", 1240),
    ("ProgressDlg", "", 1280),
    ("ExecuteAction", "", 1300),
    ("DoneDlg", "", -1),
    ("CancelledDlg", "", -2),
    ("FailedDlg", "", -3),
]

W, H = 370, 220
VISIBLE, ENABLED, SUNKEN, NOPREFIX = 1, 2, 4, 131072
SHOWN = VISIBLE + ENABLED
READY = f"NODESERVICE OR ({ENROLS})"


def text(name, y, height, words, attributes=SHOWN + NOPREFIX):
    return (name, "Text", 20, y, W - 40, height, attributes, "", words)


def title(words):
    return text("Title", 16, 18, r"{\Title}" + words)


def button(name, x, words, attributes=SHOWN):
    return (name, "PushButton", x, H - 27, 66, 17, attributes, "", words)


def edit(name, y, prop, attributes=SHOWN + SUNKEN):
    return (name, "Edit", 20, y, W - 40, 16, attributes, prop, "{400}")


RIGHT, LEFT = W - 86, W - 158
# name, attributes (visible 1, modal 2), first control, default, cancel,
# controls in the order of the Tab key.
DIALOGS = [
    ("StartDlg", 3, "Url", "Install", "Cancel", [
        title("Lend this computer to Galactus"),
        text("New", 42, 44, "In the control panel, open Fleet, Add a node, Windows. It shows the address and a token that works once.", NOPREFIX + ENABLED),
        text("Again", 42, 44, "The helper is installed on this computer already. It is brought up to date and stays the node it is. Leave both fields empty.", NOPREFIX + ENABLED),
        text("UrlLabel", 88, 10, "Node URL (https://...)"),
        edit("Url", 99, "URL"),
        text("TokenLabel", 121, 10, "Token"),
        edit("Token", 132, "TOKEN", SHOWN + SUNKEN + 2097152),
        text("What", 156, 34, "Installs a service that starts with Windows and an icon in the notification area, and keeps the computer awake, also with its lid closed. Windows asks for administrator rights."),
        button("Install", LEFT, "&Install"),
        button("Cancel", RIGHT, "Cancel"),
    ]),
    ("MissingDlg", 3, "Close", "Close", "Close", [
        title("Something is missing"),
        text("What", 42, 60, "This computer is not part of Galactus yet, so both the node URL and the token are needed."),
        button("Close", RIGHT, "&Back"),
    ]),
    ("InstalledDlg", 3, "Uninstall", "Cancel", "Cancel", [
        title("Galactus node is installed"),
        text("What", 42, 60, "Removing it stops the service and restores the earlier power settings. The computer stays listed in the control panel until you remove it there."),
        button("Uninstall", LEFT, "&Remove"),
        button("Cancel", RIGHT, "Close"),
    ]),
    ("ProgressDlg", 1, "Bar", "Bar", "Bar", [
        title("One moment"),
        text("What", 42, 44, "This takes up to a minute. When the helper is updated, jobs that are running on this computer are given the time to stop."),
        ("Bar", "ProgressBar", 20, 96, W - 40, 10, SHOWN + 65536, "", "Progress"),
    ]),
    ("DoneDlg", 3, "Close", "Close", "Close", [
        title("Done"),
        text("In", 42, 60, "The helper is running. This computer appears under Fleet in the control panel.", NOPREFIX + ENABLED),
        text("Out", 42, 60, "The helper was removed.", NOPREFIX + ENABLED),
        button("Close", RIGHT, "&Close"),
    ]),
    ("CancelledDlg", 3, "Close", "Close", "Close", [
        title("Nothing was changed"),
        button("Close", RIGHT, "&Close"),
    ]),
    ("FailedDlg", 3, "Close", "Close", "Close", [
        title("That did not work"),
        text("Why", 42, 100, "The reason is in " + LOG + ".\n\nA token works once and only for a short time: if it was used or has expired, create a new one in the control panel under Fleet, Add a node."),
        button("Close", RIGHT, "&Close"),
    ]),
]
EVENTS = [
    # dialog, control, event, argument, condition, order
    # Not a button that is grey until both are there: Windows looks at that only
    # when a field is left, so it would stay grey after the last was filled in.
    ("StartDlg", "Install", "SpawnDialog", "MissingDlg", f"NOT ({READY})", 1),
    ("StartDlg", "Install", "EndDialog", "Return", READY, 2),
    ("MissingDlg", "Close", "EndDialog", "Return", "1", 1),
    ("StartDlg", "Cancel", "EndDialog", "Exit", "1", 1),
    ("InstalledDlg", "Uninstall", "Remove", "ALL", "1", 1),
    ("InstalledDlg", "Uninstall", "EndDialog", "Return", "1", 2),
    ("InstalledDlg", "Cancel", "EndDialog", "Exit", "1", 1),
    ("DoneDlg", "Close", "EndDialog", "Return", "1", 1),
    ("CancelledDlg", "Close", "EndDialog", "Exit", "1", 1),
    ("FailedDlg", "Close", "EndDialog", "Exit", "1", 1),
]
CONDITIONS = [
    ("StartDlg", "New", "Show", "NOT NODESERVICE"),
    ("StartDlg", "Again", "Show", "NODESERVICE"),
    ("DoneDlg", "In", "Show", 'NOT (REMOVE="ALL")'),
    ("DoneDlg", "Out", "Show", 'REMOVE="ALL"'),
]
ERRORS = [(1722, "Setup could not finish. The reason is in " + LOG + ".")]


def tables():
    yield "CustomAction", "Action Type Source Target ExtendedType", "s72 i2 S72 S255 I4", 1, [a + ("",) for a in ACTIONS]
    for name, rows in ("InstallExecuteSequence", EXECUTE), ("InstallUISequence", UI):
        yield name, "Action Condition Sequence", "s72 S255 I2", 1, rows
    yield ("Dialog", "Dialog HCentering VCentering Width Height Attributes Title Control_First Control_Default Control_Cancel",
           "s72 i2 i2 i2 i2 I4 L128 s50 S50 S50", 1,
           [(d, 50, 50, W, H, a, "[ProductName]", first, default, cancel) for d, a, first, default, cancel, _ in DIALOGS])
    controls = []
    for d, _, _, _, _, cs in DIALOGS:
        # The Tab key goes round the controls that take it.
        stops = [c[0] for c in cs if c[1] in ("PushButton", "Edit")]
        for c in cs:
            after = stops[(stops.index(c[0]) + 1) % len(stops)] if c[0] in stops and len(stops) > 1 else ""
            controls.append((d,) + c + (after, ""))
    yield ("Control", "Dialog_ Control Type X Y Width Height Attributes Property Text Control_Next Help",
           "s72 s50 s20 i2 i2 i2 i2 I4 S50 L0 S50 L50", 2, controls)
    yield "ControlEvent", "Dialog_ Control_ Event Argument Condition Ordering", "s72 s50 s50 s255 S255 I2", 5, EVENTS
    yield "ControlCondition", "Dialog_ Control_ Action Condition", "s72 s50 s50 s255", 4, CONDITIONS
    yield "EventMapping", "Dialog_ Control_ Event Attribute", "s72 s50 s50 s50", 3, [("ProgressDlg", "Bar", "SetProgress", "Progress")]
    yield "TextStyle", "TextStyle FaceName Size Color StyleBits", "s72 s32 i2 I4 I2", 1, [("Normal", "Segoe UI", 8, "", ""), ("Title", "Segoe UI", 12, "", 1)]
    yield "Error", "Error Message", "i2 L0", 1, ERRORS


def idt(name, columns, types, keys, rows):
    names = columns.split()
    # In these files a line break inside a value is written as 0x19.
    cell = lambda v: str(v).replace("\n", "\x19").replace("\t", " ")
    lines = [names, types.split(), [name] + names[:keys]] + rows
    return "".join("\t".join(map(cell, line)) + "\r\n" for line in lines)


def main(exe, out, commit="unknown", released=None):
    here = os.path.dirname(os.path.abspath(__file__))
    t = time.gmtime(int(released) if released else time.time())
    # Windows compares three numbers, the first two below 256, the third below
    # 65536: year, month, minute of the month.
    version = f"{t.tm_year % 100}.{t.tm_mon}.{(t.tm_mday * 24 + t.tm_hour) * 60 + t.tm_min}"
    subprocess.run(["wixl", "--arch", "x64", "-D", "Version=" + version, "-D", "Commit=" + commit, "-D", "Exe=" + os.path.abspath(exe), "-o", out, os.path.join(here, "node.wxs")], check=True)
    with tempfile.TemporaryDirectory() as tmp:
        args = ["msibuild", out]
        for name, *rest in tables():
            path = os.path.join(tmp, name + ".idt")
            with open(path, "w", newline="", encoding="cp1252") as f:
                f.write(idt(name, *rest))
            args += ["-i", path]
        args += ["-q", "INSERT INTO `Property` (`Property`, `Value`) VALUES ('DefaultUIFont', 'Normal')"]
        args += ["-q", "INSERT INTO `Property` (`Property`, `Value`) VALUES ('MsiHiddenProperties', 'TOKEN')"]
        args += ["-q", "UPDATE `Property` SET `Value` = 'URL;TOKEN;WIX_DOWNGRADE_DETECTED;WIX_UPGRADE_DETECTED' WHERE `Property` = 'SecureCustomProperties'"]
        subprocess.run(args, check=True)
    print(f"{out}: version {version}")


if __name__ == "__main__":
    if len(sys.argv) < 3:
        sys.exit(__doc__)
    main(*sys.argv[1:])
