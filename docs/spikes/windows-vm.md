# Spike: Windows VM on a Linux node (R7.6, D6)

**Removed on 2026-12-26 at the owner's wish (D177).** The code named here is in the
history only (last in `0f3418c`). Kept for what it found about toolchains on Windows,
services without a desktop, and licences.

Researched and built 2026-12-21. Code: `internal/winvm`, `cmd/galactus-winvm`,
`nix/winvm.nix`. Numbers in brackets refer to the Sources list at the end.

## Conclusion

- It works as designed on the host side: a Linux node can run a Windows
  guest on QEMU/KVM inside a systemd unit with a CPU quota and a memory
  limit, install it unattended, and have it enrol as its own node.
- **The guest side is untested.** No Windows ISO was available and none was
  downloaded. Everything a Windows guest has to do (read the answer file,
  load the drivers, run the first-boot script, obey the balloon, accept a
  hot-added CPU) is written from documentation. Expect a day of fixing
  against a real ISO before the first green install.
- Licensing is the owner's job and cannot be automated away. The owner
  supplies the ISO and, where needed, the key. Evaluation media are free but
  time-limited and are licensed for evaluation, not for standing CI.
- The split is half live. Cores: the quota changes live and exactly; vCPUs
  can be added live but never removed. Memory: can be lowered and raised
  live below the boot size through the balloon, if the guest cooperates;
  raising above the boot size needs a VM restart.
- Recommended guest: Windows Server 2025 with Desktop Experience (no TPM, no
  secure boot, 180-day evaluation, winget and GUI available), or Windows 11
  IoT Enterprise LTSC 2024 where a client OS matters. Plain Windows 11 works
  on paper but needs TPM and secure boot and is the heaviest option.
- Toolchains: Scoop with a `scoopfile.json` in the project, plus a
  `.vsconfig` for MSVC installed with Microsoft's own bootstrapper.

## Licensing, stated plainly

Galactus does not ship, download or activate Windows. `internal/winvm`
refuses to build an answer file unless `guest.accept_eula` is set, never
writes a product key the owner did not supply (there is a test for that),
and contains nothing that resets or extends an evaluation period.

- **Evaluation ISOs** (Microsoft Evaluation Center, no key needed) [1][2]:
  Windows 11 Enterprise and Windows 11 Enterprise LTSC 2024: 90 days.
  Windows 11 IoT Enterprise LTSC: 90 days. Windows Server 2022 and 2025:
  180 days, and they must activate over the internet within 10 days. After
  expiry the desktop turns black and the machine shuts down every hour.
- The licence terms allow evaluation use only: not "in a live operating
  environment", not after the period [3]. Whether a build-and-test VM is
  evaluation is a legal judgement; a permanently running CI node most
  likely is not. Reinstalling a fresh evaluation every 90 or 180 days is
  technically trivial with this package (destroy, create, start) and is
  exactly the kind of thing the owner has to decide about, not the tool.
- `slmgr /rearm` is a documented command [4]. How often an evaluation can be
  re-armed is not documented by Microsoft. Galactus does not run it.
- **Own licence.** A retail Windows 11 licence covers one device, "physical
  or virtual", and may be moved between the owner's devices. A preinstalled
  (OEM) licence stays with the machine it came on. The terms do not mention
  the host OS. Use requires activation with a genuine key [3].
- Running unactivated is not licensed use, whatever Windows technically
  tolerates (not verified this session what it tolerates).
- Generic KMS client keys published by Microsoft select an edition during
  Setup and license nothing [5]. The package does not embed them. If Setup
  on a multi-edition retail ISO insists on a key, the owner enters their own
  in `guest.product_key`.
- **Windows Server** is licensed per physical core of the host (minimum 16
  per server), or per virtual core with Software Assurance or a subscription
  [6]. That is expensive for a hobby node; the evaluation is the realistic
  way to try it.

## How the VM is built

### Machine

`q35`, KVM, `-cpu host` with the Hyper-V enlightenments QEMU recommends [7],
one socket (client Windows uses at most two), UEFI from OVMF, virtio-blk
disk (qcow2, sparse, discard), virtio-net on user-mode networking, virtio
balloon, standard VGA with VNC on a unix socket in the state directory for
watching the installation, USB tablet for absolute pointer input, COM1 into
a log file, QMP on a unix socket.

- **Windows 11** requires UEFI, "Secure Boot capable" firmware and TPM 2.0,
  4 GB RAM, 64 GB disk, 2 cores [8]. `tpm: true` starts `swtpm` and adds a
  `tpm-crb` device; `secure_boot: true` uses the OVMF build with secure boot
  and the variable store with Microsoft's keys enrolled
  (`OVMFFull`, `OVMF_VARS.ms.fd` in nixpkgs) with SMM on.
- **Windows Server 2025** needs neither TPM nor secure boot, 2 GB RAM, 32 GB
  disk, and a CPU with SSE4.2 and POPCNT (hence `-cpu host`) [9].
- **Windows 11 IoT Enterprise LTSC 2024** lists TPM and secure boot as
  optional, 2 GB RAM, 16 GB disk; supported until 2034 [10].
- Windows 10 Enterprise LTSC 2021 ends support on 2027-01-12. Do not start
  with it.

### Unattended installation

`Create` builds a small ISO (label `GALACTUS`, ISO 9660 with Joliet, made
with xorriso) that is attached as a second CD-ROM next to the owner's
Windows ISO:

```
autounattend.xml            answer file
galactus/firstboot.ps1      runs at the first logon
galactus/galactus-node.exe  Windows build of the helper
galactus/enrol-token        one-time enrolment token
galactus/enrol.json         control plane URL and node name
drivers/<name>/             viostor, NetKVM, Balloon, vioserial, viorng
```

- Windows Setup looks for `Autounattend.xml` in the root of removable media,
  read-write first, then read-only such as a CD [11]. Both CD drives sit on
  the built-in AHCI controller, which Setup reads without drivers.
- The answer file loads the storage and network drivers in the windowsPE
  pass (`Microsoft-Windows-PnpCustomizationsWinPE`) [12]. A CD's drive
  letter is not predictable, so every path is listed for D: to K:. Whether
  Setup tolerates the paths that do not exist is commonly reported but was
  not verified.
- It partitions disk 0 for UEFI (EFI 300 MB, MSR 16 MB, Windows) [13],
  selects the edition by image name or index, accepts the licence terms on
  the owner's instruction, creates one local administrator, turns on
  automatic logon, and runs one first-logon command.
- A local account through the answer file skips the Microsoft account
  screens in all versions according to Microsoft's reference [14]; the
  interactive bypasses were removed in 2025 but this path is reported to
  work up to 26H2 [15]. Not tested here.
- The drivers come from nixpkgs' `virtio-win` (0.1.302, BSD-3-Clause,
  redistributable), which is an unpacked tree, so only the directories for
  the configured Windows version are copied, without debug symbols.
- **"Press any key to boot from CD or DVD".** The Windows medium shows this
  for a few seconds under UEFI and gives up if nobody presses a key. On the
  very first boot `Start` therefore sends Enter through QMP once a second
  for 25 seconds. The disk is first in the boot order, so later boots go to
  the installed system and never start Setup again.
- Known risk: Windows 11 24H2 introduced a new Setup front end, and forum
  reports disagree on whether it is pickier about answer files [16]. Test
  on the exact ISO build.

### First boot inside the guest

`firstboot.ps1` installs the remaining drivers with `pnputil`, installs the
balloon service, disables sleep, waits for a network address, copies the
helper to `C:\Program Files\Galactus`, runs its enrolment with the token
file, deletes the token, registers the helper to start, and reports each
step as a line on COM1. The host reads those lines from `serial.log`;
`Status` shows them, and on `firstboot-done` it marks the VM installed,
deletes the config drive (it holds the token and the account password) and
stops attaching the installation media.

The helper is started by a **scheduled task at logon** of the automatically
logged-on user, not as a service. Windows services run in session 0 and
cannot show windows [17]; a logon task runs in the desktop session, so GUI
tests and screenshots work, and the helper needs no service code. The cost
is a permanent automatic logon with the password stored in the registry,
which is acceptable for a disposable test VM and matches D5 (jobs run as
the user, no isolation). `helper.start: "service"` registers a real service
instead; the helper must then implement the service control protocol
(`golang.org/x/sys/windows/svc`).

### Network

User-mode networking (`-netdev user`) is enough: the helper only dials out.
The guest gets NAT and DNS from QEMU, nothing can connect in, and no root,
bridge or tap device is needed [18]. ICMP mostly does not work. QEMU's docs
say passt is faster and it is supported natively since QEMU 10.1; switch if
network throughput ever matters. Previews (`tunnel.open`) go through the
helper's own connection, so they need no port forward.

## Resources: what is live and what needs a restart

The VM's share is enforced on the host: QEMU runs in a transient systemd
service (`galactus-winvm-<name>.service`) with `CPUQuota` and `MemoryMax`,
changed live with `systemctl set-property --runtime`. A service rather than
a scope, so the VM survives a restart of the node helper. Under a user
manager this needs the `cpu` and `memory` controllers delegated; upstream
systemd and NixOS delegate both. `Start` checks this and fails with an
explanation otherwise. `cpuset` is not delegated by default, so there is no
core pinning.

| Change | Live? | How | Caveat |
|---|---|---|---|
| Fewer cores | yes | lower `CPUQuota` | guest keeps its vCPUs, each gets slower |
| More cores, up to `max_cpus` | yes | raise quota, hot-add vCPUs (QMP `device_add`) | guest support unverified, see below |
| More cores than `max_cpus` | no | restart | |
| Less memory | yes, if the guest agrees | balloon, then lower `MemoryMax` | guest may refuse under memory pressure |
| More memory, up to boot size | yes | raise `MemoryMax`, deflate balloon | |
| More memory than boot size | no | restart | |
| Disk size | no | not implemented | |

- **CPU.** Microsoft documents hot-add of processors since Server 2008 and
  no hot-remove [19]. For client Windows it works by user reports only, and
  virtualization-based security is reported to break it on recent builds.
  The quota is what enforces the share either way. Throttling a guest that
  has more vCPUs than quota can stall a vCPU that holds a lock;
  `hv-spinlocks` softens this. Advice: boot with the largest share the
  owner is likely to grant and treat hot-add as a bonus.
- **Memory.** The Windows balloon driver inflates and deflates on request
  but has no free page reporting, so the guest never returns memory on its
  own [20]. `SetMemory` asks, waits until the guest has released the memory
  and only then lowers the cgroup limit; lowering it first would get QEMU
  killed by the kernel. If the guest does not comply in time the old share
  stays and the caller gets `ErrGuestUnresponsive`.
- **virtio-mem** would allow growing beyond the boot size. The Windows
  driver ships in virtio-win but is called a technology preview, with open
  bugs on shutdown and unplug [21]. Not used.
- A Windows guest touches all its memory at boot, so the host should count
  the full boot size as used, not what the guest reports as free.

## Toolchains on Windows nodes (R8.2)

Recommendation: **Scoop**, declared with a `scoopfile.json` in the project
root (Scoop's own export/import format: buckets with their git commit, apps
with versions), and for C/C++ a `.vsconfig` (Visual Studio's own component
list) installed with Microsoft's `vs_buildtools.exe --quiet --wait
--norestart --config .vsconfig`. Two native formats, nothing invented.

Why Scoop:

- winget does not run in the system context, is unavailable before the
  first logon, unsupported on Server 2019/2022, absent on Server Core and
  needs a manual bootstrap on LTSC [22]. It would work on the recommended
  guests but not on every Windows node an owner might plug in.
- Chocolatey's community repository is rate-limited and its maintainers
  discourage organisational use; reliable use means running an own feed
  [23].
- Scoop needs only PowerShell, installs per user without administrator
  rights (which fits "runs as the user"), keeps a download cache
  (`SCOOP_CACHE`) that can live next to the workspace caches, and its
  buckets are git repositories that can be pinned to a commit.
- Scoop has no MSVC. Neither do the others in a better way: they wrap the
  same Microsoft bootstrapper. Calling it directly with a committed
  `.vsconfig` is Microsoft's own documented unattended recipe [24]. Note
  that Build Tools need a Visual Studio licence except for building open
  source dependencies.

The other view: if Windows nodes will only ever be Windows 11 or Server
2025 with a logged-on user, `winget configure` with a `configuration.winget`
file is the Microsoft-endorsed declarative route and installs MSVC too.

Protocol consequence: `proto.Toolchain` needs a value for this (suggested
`"scoop"`), and `ToolchainAuto` on Windows should use it when the workspace
has a `scoopfile.json`.

## Verified and not verified

Verified by running it on this machine (NixOS, QEMU 11.1.2, KVM usable,
systemd 262, virtio-win 0.1.302, OVMF 202611, swtpm 0.10.1):

- QEMU starts with the generated command line under KVM and under TCG, with
  and without TPM and secure boot, as a systemd user service and as a plain
  daemon, and sits in the firmware (there is no OS on the disk).
- `cpu.max` and `memory.max` of the unit's cgroup have the configured
  values and follow `SetCPUs` live; QEMU is in that cgroup.
- vCPU hot-add through QMP (1 to 3 vCPUs), key presses, balloon commands,
  the stop escalation (power button, timeout, quit), swtpm exiting with
  QEMU, start failure reporting, the error for a missing or unreadable
  `/dev/kvm`.
- The config drive: built, read back with xorriso, every file compared;
  volume label; Joliet tree present (checked with isoinfo).
- The answer file is well-formed XML with the expected structure; the
  password survives XML escaping.
- `nix/winvm.nix` builds against the flake's nixpkgs.

Not verified, written from documentation:

- Everything inside Windows: that Setup accepts the answer file, finds the
  drivers, that the key presses arrive at the right moment, that the
  PowerShell script runs without error, that COM1 output arrives, that
  automatic logon and the scheduled task behave as intended.
- Balloon behaviour and CPU hot-add in a Windows guest.
- The helper's command line (`galactus-node enrol --server --token-file
  --name`, `galactus-node run`): the helper did not exist yet. Both are
  configurable (`helper.enrol_args`, `helper.run_args`).
- Licence statements are quotations from the cited pages, not legal advice.
  The licence text inside the evaluation ISOs was not read.

## Sources

Accessed 2026-12-21. Dates are the pages' own.

1. Microsoft Evaluation Center, Windows 11 Enterprise; Windows 11 IoT
   Enterprise LTSC (undated).
   https://www.microsoft.com/en-us/evalcenter/evaluate-windows-11-enterprise
2. Microsoft Evaluation Center, Windows Server 2025 (undated).
   https://www.microsoft.com/en-us/evalcenter/evaluate-windows-server-2025
3. Microsoft Software License Terms, Windows 11, April 2024, sections 2, 4
   and 5.
   https://www.microsoft.com/content/dam/microsoft/usetm/documents/windows/11/oem-(pre-installed)/UseTerms_OEM_Windows_11_English.pdf
4. Slmgr.vbs options, 2026-02-16.
   https://learn.microsoft.com/en-us/windows-server/get-started/activation-slmgr-vbs-options
5. KMS client activation keys, 2026-04-02.
   https://learn.microsoft.com/en-us/windows-server/get-started/kms-client-activation-keys
6. Microsoft Product Terms, Windows Server.
   https://www.microsoft.com/licensing/terms/productoffering/WindowsServerStandardDatacenterEssentials/EAEAS
7. QEMU, Hyper-V enlightenments, master (11.2.50).
   https://www.qemu.org/docs/master/system/i386/hyperv.html
8. Windows 11 requirements, 2026-07-21.
   https://learn.microsoft.com/en-us/windows/whats-new/windows-11-requirements
9. Windows Server hardware requirements, 2026-08-10.
   https://learn.microsoft.com/en-us/windows-server/get-started/hardware-requirements
10. Windows IoT Enterprise system requirements, 2026-02-26; lifecycle pages.
    https://learn.microsoft.com/en-us/windows/iot/iot-enterprise/Hardware/System_Requirements
11. Windows Setup automation overview, 2021-10-01.
    https://learn.microsoft.com/en-us/windows-hardware/manufacture/desktop/windows-setup-automation-overview
12. Unattend reference, PnpCustomizationsWinPE DriverPaths, 2021-03-18.
    https://learn.microsoft.com/en-us/windows-hardware/customize/desktop/unattend/microsoft-windows-pnpcustomizationswinpe-driverpaths
13. UEFI/GPT-based hard drive partitions, 2026-09-09.
    https://learn.microsoft.com/en-us/windows-hardware/manufacture/desktop/configure-uefigpt-based-hard-drive-partitions
14. Unattend reference, Shell-Setup LocalAccounts and AutoLogon, 2020-11-05.
    https://learn.microsoft.com/en-us/windows-hardware/customize/desktop/unattend/microsoft-windows-shell-setup-useraccounts-localaccounts
15. C. Schneegans, unattend generator usage notes (repository updated
    December 2026). https://schneegans.de/windows/unattend-generator/usage/
16. Forum reports on 24H2/25H2 Setup and answer files.
    https://www.elevenforum.com/t/w11-24h2-autounattend-file-that-doesnt-work.29057
17. Interactive services (session 0 isolation), 2025-04-15.
    https://learn.microsoft.com/en-us/windows/win32/services/interactive-services
18. QEMU, network emulation, master.
    https://www.qemu.org/docs/master/system/devices/net.html
19. Introduction to dynamic hardware partitioning, 2025-03-25.
    https://learn.microsoft.com/en-us/windows-hardware/drivers/kernel/introduction-to-dynamic-hardware-partitioning
20. virtio-win guest drivers, Balloon sources and issue #899 (maintainer
    comment 2026-08-24).
    https://github.com/virtio-win/kvm-guest-drivers-windows
21. virtio-mem project page, 2026-01-19; virtio-win issues #1560, #1444.
    https://virtio-mem.gitlab.io/
22. WinGet documentation and troubleshooting, 2026-07-21; winget-cli README.
    https://learn.microsoft.com/en-us/windows/package-manager/winget/
23. Chocolatey community packages disclaimer (read through a summariser).
    https://docs.chocolatey.org/en-us/community-repository/community-packages-disclaimer/
24. Install Build Tools into a container.
    https://learn.microsoft.com/en-us/visualstudio/install/build-tools-container
