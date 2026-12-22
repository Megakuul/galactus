# Spike: Firecracker and microVM GPU support (basis of D4)

Researched 2026-12-21. Covers the first item of "To verify" in STATUS.md.
Numbers in brackets, such as [3], refer to the Sources list at the end.

## Conclusion

- D4 stands: Linux nodes should keep using rootless containers.
- The premise "Firecracker has no GPU support" is no longer literally true.
  Firecracker 1.19.0, released 2026-12-17, added PCI device passthrough
  through VFIO as a developer preview, and its docs name GPUs as a use [1][2].
- That does not help Galactus. Passthrough takes the GPU away from the host
  desktop, pins all guest memory, and cannot be combined with Firecracker's
  balloon or memory hotplug [2]. Firecracker still has no virtual GPU, no
  host directory sharing and no vCPU hotplug [4][5].
- The only way to share one GPU between a VM and a desktop in use on
  ordinary hardware is a paravirtual GPU (QEMU or crosvm). It gives OpenGL
  and Vulkan, not CUDA, and QEMU says to use it only with trusted guests [10].
- A microVM tier for CPU-only jobs would cost build speed (file sharing over
  virtiofs is several times slower on small-file work), about 0.3 to 1.2 s
  per start and about 70 to 100 MB per idle VM [14]. Its benefit, isolation
  against a hostile agent, is outside the threat model of D3.
- Recommendation: do not build a microVM tier now. Reword the Reason of D4.

Proposed Reason text for the D4 row:

> Sharing the GPU with the desktop in use needs the host's own driver: a
> microVM gets a GPU only by exclusive passthrough (Firecracker 1.19, preview)
> or as a virtual GPU without CUDA; containers also resize live at no cost

## Findings per hypervisor

### Firecracker (latest: v1.19.0, 2026-12-17)

- PCI: optional PCI transport (`--enable-pci`) since v1.13.0, released
  2025-08-28 [3]. PCI hotplug of virtio devices came as a preview in v1.16.0
  (2026-06-04) [3].
- GPU passthrough: v1.19.0 adds "PCI device passthrough with VFIO" [1]. The
  doc page is marked Developer Preview and lists GPUs, network adapters and
  NVMe drives as examples [2]. Limits stated there: the device must be
  unbound from its host driver and bound to `vfio-pci`, together with every
  device in its IOMMU group; all guest memory is allocated and pinned; no
  balloon, no virtio-mem and no pmem alongside a VFIO device; no snapshots
  while attached; no ROM BAR, no legacy MSI or INTx, no BAR resizing [2].
- The old GPU issue #1179 (opened 2019) was closed on 2026-09-30 in favour of
  the VFIO tracking issue #5679, which is still open. A maintainer wrote
  there on 2026-11-19 that mediated devices are not planned and that SR-IOV
  virtual GPUs are expected to work [6][7].
- Virtual GPU: none. The device API has no GPU and no file system endpoint
  [4]. The file sharing request #1180 was closed in 2020 [8].
- Memory hotplug: virtio-mem since v1.14.0 (2025-12-17) [3][9].
- Balloon: free page reporting and free page hinting since v1.14.0. The
  current doc marks hinting as developer preview [3][9].
- vCPU hotplug: not available. Issue #2609 is open; a maintainer wrote on
  2026-01-15 that it is de-prioritised for lack of a use case [5]. v1.19.0
  only raised the vCPU maximum to 64 [1].

### Cloud Hypervisor (latest: v55.0, 2026-11-19; fix release v54.2, 2026-12-15)

- VFIO passthrough: built in, with hotplug. v55.0 deprecates the legacy VFIO
  interface in favour of iommufd. NVIDIA GPUs are an explicit target [11][12].
- Virtual GPU: none upstream. The generic vhost-user doc says "Virtio-GPU is
  known to not work" and that the QEMU variant "will never be implemented"
  [12]. A display was called an anti-goal in 2021; the Spectrum OS project
  maintains an out-of-tree patch set using crosvm's GPU device (comment of
  2024-01-16) [13].
- Memory hotplug: virtio-mem is the default method; ACPI memory hotplug is
  deprecated [12]. Balloon with free page reporting exists [12].
- vCPU hotplug: supported, add and remove, through ACPI [12].
- virtiofs: supported through an external virtiofsd, hotpluggable. DAX is
  "not available in Cloud Hypervisor" [12].

### crosvm and QEMU

- QEMU (docs for version 11.2.50) documents these virtio-gpu modes: virgl
  (OpenGL, capped at 4.3 by default), Venus (Vulkan, needs virglrenderer
  1.0.0 and host Linux 6.13), DRM native context (AMD, Intel i915, Freedreno,
  Asahi, Panfrost; no NVIDIA entry), rutabaga with gfxstream, and a
  vhost-user GPU that runs the graphics stack in a separate process [10].
- The same page calls 3D acceleration "still an evolving field" and says
  "You should only ever enable 3D acceleration with trusted guests" [10].
- crosvm: the build has features for basic virtio-gpu, virglrenderer and
  gfxstream, on top of rutabaga_gfx 0.1.90 [15]. I found no current crosvm
  doc page on maturity; the book URL I tried returned 404.
- Compute: none of these pages mention CUDA, OpenCL or NVIDIA [10]. A
  Phoronix report of 2026-08-17 (seen in search results only) says ROCm
  support for native context was still unmerged in virglrenderer [16].

### Sharing one GPU between guest and host desktop

| Method | Host desktop keeps GPU | APIs in guest | Hardware |
|---|---|---|---|
| Container, render node | yes | all, incl. CUDA | any |
| VFIO passthrough | no, exclusive | all, incl. CUDA | IOMMU needed |
| virgl / Venus | yes | OpenGL, Vulkan | any with Mesa-capable host |
| DRM native context | yes | OpenGL, Vulkan | AMD, Intel, some ARM |
| SR-IOV / vGPU | yes | all | vendor specific, see below |

- Intel: on 2025-07-01 the upstream Xe driver enabled SR-IOV only on Panther
  Lake; Alder Lake and older were called unlikely [17]. Phoronix headlines
  from 2026 report Nova Lake enablement and vGPU profile work for Linux 7.5
  (search results only, pages returned 403) [16].
- NVIDIA: vGPU is a licensed product on "NVIDIA GPUs that support NVIDIA vGPU
  software"; an unlicensed vGPU is degraded after 20 minutes [18].
- AMD: the open GIM driver (2025) is out of tree and aimed at data centre
  cards; a mainline SR-IOV host RFC was posted 2026-12-04 (search results
  only) [16].

### Comparison

| | Firecracker 1.19 | Cloud Hypervisor 55 | QEMU 11 / crosvm | Container |
|---|---|---|---|---|
| GPU passthrough | preview | yes | yes | not needed |
| Virtual GPU | no | no | yes | not needed |
| GPU shared with desktop | no | no | yes, no CUDA | yes |
| Memory resize live | virtio-mem | virtio-mem | virtio-mem | cgroup |
| Memory returned to host | reporting | reporting | reporting | immediate |
| vCPU resize live | no | yes | yes (QEMU) | cgroup |
| Host directory sharing | no | virtiofs | virtiofs | bind mount |

QEMU and crosvm hotplug and virtiofs entries are from memory, not checked.

## Cost of a microVM tier for CPU-only jobs

All figures depend on the workload and the setup. Small-file and metadata
work suffers most; long compiles of few large files suffer least.

File sharing:

- A vendor blog of 2026-12-20 measured on one machine, under nested
  virtualisation, with 2 vCPUs and 2 GiB per sandbox [14]. Unpacking 20,000
  small files: host 0.56 s, runc bind mount 0.60 s, Firecracker and Cloud
  Hypervisor on virtio-blk about 2.6 s, virtiofs 12.7 s (Cloud Hypervisor)
  to 86.8 s (Kata with Dragonball). `git add` plus commit: host 4.06 s,
  virtio-blk 5.8 to 6.2 s, virtiofs 33.5 to 144.8 s.
- Kernel build in a guest, 2021: 2 min on a guest-local disk, 5 min on
  virtiofs with `cache=always`, 3.5 min on NFS. In later runs in the same
  report DAX brought virtiofs from about 4m04 to 3m36, and from about 4m25
  to 3m28 when output was written through the share [19].
- Kernel build in a guest, 2020: virtiofs default 4m01, `cache=none` 10m30,
  9p about 9m40. No native baseline [20].
- fio, 2020: with `cache=auto`, DAX raised random reads from 78 to 587 MB/s;
  the gain vanished once data exceeded the DAX window. No native baseline
  [21].
- DAX is not usable in practice here: Cloud Hypervisor does not offer it
  [12] and Firecracker has no virtiofs at all [4].
- Summary: virtio-blk costs roughly 1.5x to 5x on small-file work against a
  bind mount; virtiofs without DAX costs roughly 2.5x on a kernel build and
  8x to 20x or more on small-file work. A block device avoids the worst of
  it but then the working tree must be copied in and out.

Start time and memory:

- Firecracker specifies at most 125 ms to guest init and at most 5 MiB VMM
  overhead for a 1 vCPU, 128 MiB guest [22].
- Measured full create-run-destroy cycle: runc 0.42 s, Firecracker 0.72 s,
  Cloud Hypervisor 1.60 s. Idle memory per sandbox: runc about 0, Firecracker
  73 MB, Cloud Hypervisor 99 MB [14].
- Inferred: without DAX the guest keeps its own page cache on top of the
  host's, so file data can be held twice, and guest memory returns to the
  host only through free page reporting or virtio-mem unplug.

Live limits (R7.3):

- Memory can be resized with virtio-mem in both VMMs, in block-sized steps
  and only if the guest can free the blocks [9][12].
- Cores: Firecracker cannot add or remove vCPUs [5]. Inferred workaround:
  boot with the maximum and throttle the VMM process with a host cgroup; the
  guest then still sees all vCPUs.

Nix store (inferred, not measured): sharing the host `/nix/store` over
virtiofs is the small-file, metadata-heavy case above. The alternative is a
read-only disk image of the needed closure, which adds a build step and
loses the instant sharing that a bind mount gives.

What a microVM tier would be good for: a separate guest kernel, so a kernel
exploit or a container escape does not reach the host; a different kernel or
OS than the host; snapshot and restore. D3 limits the threat model to
accidents and prompt injection, so none of this is needed today. If the
threat model changes, Cloud Hypervisor fits better than Firecracker (it has
virtiofs and vCPU hotplug), for CPU-only jobs, with the working tree on a
block device.

## Verified vs inferred

Verified, read today in the named source:

- Firecracker release notes, changelog and docs: VFIO in 1.19.0 and all its
  listed limits, PCI in 1.13.0, virtio-mem and balloon features in 1.14.0,
  no GPU or file system device in the API [1][2][3][4][9].
- Firecracker issues #1179, #5679, #2609, #1180: state, dates and the quoted
  maintainer positions [5][6][7][8].
- Cloud Hypervisor releases and docs: VFIO, hotplug, virtio-mem default, no
  DAX, virtio-gpu not working [11][12][13].
- QEMU virtio-gpu doc page, crosvm Cargo.toml [10][15].
- Intel status of 2025-07-01, NVIDIA licensing page [17][18].
- Benchmark figures, read through a page summariser rather than raw [14]
  [19][20][21].

Inferred or not verified:

- CUDA does not work through virgl, Venus or native context. No source says
  so directly; the QEMU docs simply list no compute path and no NVIDIA
  driver. Stated from memory: CUDA needs NVIDIA's own kernel driver in the
  guest, which only passthrough or vGPU provides.
- Whether Venus or virgl work on a host with NVIDIA's proprietary driver.
- NVIDIA vGPU on consumer GeForce cards (from memory: not supported).
- Current Intel SR-IOV state after July 2025, AMD SR-IOV state, ROCm native
  context: Phoronix pages returned 403, only search summaries were seen.
- Nobody was found testing a consumer GPU with Firecracker 1.19 passthrough.
- crosvm maturity and its vhost-user GPU; QEMU hotplug and virtiofs details.
- No current kernel-build benchmark with a native baseline was found; the
  build figures are from 2020 and 2021. The 2026 figures come from one vendor
  blog under nested virtualisation.
- Page cache duplication, the cgroup workaround for cores, Nix store notes.

## Sources

All accessed 2026-12-21.

1. Firecracker v1.19.0 release notes, 2026-12-17.
   https://github.com/firecracker-microvm/firecracker/releases/tag/v1.19.0
2. Firecracker docs/device-passthrough.md, last commit 2026-12-04.
   https://github.com/firecracker-microvm/firecracker/blob/main/docs/device-passthrough.md
3. Firecracker CHANGELOG.md; v1.13.0 2025-08-28, v1.14.0 2025-12-17,
   v1.16.0 2026-06-04.
   https://github.com/firecracker-microvm/firecracker/blob/main/CHANGELOG.md
4. Firecracker docs/device-api.md, last commit 2026-12-15.
   https://github.com/firecracker-microvm/firecracker/blob/main/docs/device-api.md
5. Firecracker issue #2609 "Hot-plug vCPUs", open, last activity 2026-01-15.
   https://github.com/firecracker-microvm/firecracker/issues/2609
6. Firecracker issue #1179, hardware-accelerated inference, closed
   2026-09-30.
   https://github.com/firecracker-microvm/firecracker/issues/1179
7. Firecracker issue #5679 "VFIO device passthrough support", open, last
   activity 2026-11-23.
   https://github.com/firecracker-microvm/firecracker/issues/5679
8. Firecracker issue #1180 "Host Filesystem Sharing", closed 2020-08-11.
   https://github.com/firecracker-microvm/firecracker/issues/1180
9. Firecracker docs/memory-hotplug.md and docs/ballooning.md, last commit
   2026-11-30.
   https://github.com/firecracker-microvm/firecracker/blob/main/docs/memory-hotplug.md
10. QEMU documentation, virtio-gpu, version 11.2.50, copyright 2026.
    https://www.qemu.org/docs/master/system/devices/virtio/virtio-gpu.html
11. Cloud Hypervisor releases; v55.0 2026-11-19, v54.2 2026-12-15.
    https://github.com/cloud-hypervisor/cloud-hypervisor/releases
12. Cloud Hypervisor docs: vfio.md (2026-11-25), hotplug.md (2026-11-25),
    memory.md (2026-12-10), fs.md and generic-vhost-user.md (2026-11-12),
    balloon.md, device_model.md.
    https://github.com/cloud-hypervisor/cloud-hypervisor/tree/main/docs
13. Cloud Hypervisor issue #3212 "Virtio-gpu and VNC", closed, last
    activity 2024-01-16.
    https://github.com/cloud-hypervisor/cloud-hypervisor/issues/3212
14. AgentConnect blog, "Agent sandboxes, benchmarked", 2026-12-20.
    https://www.agentconnect.md/blog/agent-sandbox-microvm-benchmarks/
15. crosvm Cargo.toml, main branch as of 2026-12-21.
    https://github.com/google/crosvm/blob/main/Cargo.toml
16. Phoronix, search result summaries only: ROCm in VMs (2026-08-17), Nova
    Lake SR-IOV (2026-05), Xe vGPU profiles (2026-11), AMDGPU SR-IOV host
    RFC (2026-12-04).
    https://phoronix.com/news/AMD-ROCm-Better-QEMU-VM
    https://phoronix.com/news/intel-nova-lake-graphics-sr-iov
    https://phoronix.com/news/Linux-7.5-Intel-Xe-vGPU-Profile
    https://phoronix.com/news/AMDGPU-PF-SR-IOV-Host-Driver
17. LKML, "Re: Intel Xe SR-IOV support status", 2025-07-01.
    https://lkml.indiana.edu/hypermail/linux/kernel/2507.0/01272.html
18. NVIDIA vGPU Client Licensing User Guide, last updated 2026-12-11.
    https://docs.nvidia.com/vgpu/latest/grid-licensing-user-guide/intro-to-grid-licensing.html
19. Red Hat Bugzilla 1924337, "virtiofs performs worse than nfs", opened
    2021-02-02, closed 2022-08-02.
    https://bugzilla.redhat.com/show_bug.cgi?id=1924337
20. qemu-devel, D. A. Gilbert, virtiofs kernel build timings, 2020-09-21.
    https://lists.nongnu.org/archive/html/qemu-devel/2020-09/msg07509.html
21. virtio-fs list, V. Goyal, "Some performance numbers for virtiofs, DAX
    and virtio-9p", 2020-12-10.
    https://www.mail-archive.com/virtio-fs@redhat.com/msg02371.html
22. Firecracker SPECIFICATION.md, last commit 2026-04-08.
    https://github.com/firecracker-microvm/firecracker/blob/main/SPECIFICATION.md
