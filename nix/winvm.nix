# Runtime for Windows VMs on Linux nodes (internal/winvm, requirement R7.6).
#
# Builds a directory with everything the Go package executes or reads:
#
#   bin/qemu-system-x86_64, qemu-img, swtpm, xorriso
#   bin/galactus-winvm-env   runs a command with PATH and the variables below
#   share/galactus-winvm/OVMF_CODE.fd   UEFI firmware (secure boot, TPM)
#   share/galactus-winvm/OVMF_VARS.fd   variable store template with the
#                                       Microsoft secure boot keys enrolled
#   share/galactus-winvm/virtio-win     unpacked virtio drivers for Windows
#
# No Windows installation medium is included or fetched: the owner supplies
# their own ISO. systemd-run and systemctl are taken from the host, because
# they must match the running systemd.
#
# Use from the flake:
#
#   winvm-runtime = pkgs.callPackage ./nix/winvm.nix { };
#
# and wrap the node helper with `winvm-runtime.wrapperArgs`, or run anything
# under `${winvm-runtime}/bin/galactus-winvm-env`.
{
  lib,
  stdenv,
  runCommand,
  makeWrapper,
  qemu_kvm,
  OVMFFull,
  swtpm,
  virtio-win,
  xorriso,
}:

assert lib.assertMsg stdenv.hostPlatform.isx86_64 "galactus winvm: Windows guests are only supported on x86_64 Linux hosts";
assert lib.assertMsg stdenv.hostPlatform.isLinux "galactus winvm: Windows guests are only supported on x86_64 Linux hosts";

let
  firmware = OVMFFull.fd;
  env = {
    GALACTUS_WINVM_OVMF_CODE = "${firmware}/FV/OVMF_CODE.ms.fd";
    GALACTUS_WINVM_OVMF_VARS = "${firmware}/FV/OVMF_VARS.ms.fd";
    GALACTUS_WINVM_VIRTIO_WIN = "${virtio-win}";
  };
  tools = [
    qemu_kvm
    swtpm
    xorriso
  ];
  # Arguments for makeWrapper, to wrap galactus-node with the same
  # environment that galactus-winvm-env provides.
  wrapperArgs = [
    "--prefix"
    "PATH"
    ":"
    (lib.makeBinPath tools)
  ]
  ++ lib.concatLists (
    lib.mapAttrsToList (name: value: [
      "--set-default"
      name
      value
    ]) env
  );
in
runCommand "galactus-winvm-runtime"
  {
    nativeBuildInputs = [ makeWrapper ];
    passthru = {
      inherit env tools wrapperArgs;
    };
    meta = {
      description = "QEMU, UEFI firmware, TPM emulator and virtio drivers for Galactus Windows VMs";
      platforms = [ "x86_64-linux" ];
    };
  }
  ''
    mkdir -p $out/bin $out/share/galactus-winvm
    ln -s ${qemu_kvm}/bin/qemu-system-x86_64 ${qemu_kvm}/bin/qemu-img $out/bin/
    ln -s ${swtpm}/bin/swtpm $out/bin/
    ln -s ${xorriso}/bin/xorriso $out/bin/
    ln -s ${env.GALACTUS_WINVM_OVMF_CODE} $out/share/galactus-winvm/OVMF_CODE.fd
    ln -s ${env.GALACTUS_WINVM_OVMF_VARS} $out/share/galactus-winvm/OVMF_VARS.fd
    ln -s ${virtio-win} $out/share/galactus-winvm/virtio-win

    makeWrapper ${stdenv.shell} $out/bin/galactus-winvm-env \
      --add-flags "-c 'exec \"\$@\"' galactus-winvm-env" \
      ${lib.escapeShellArgs wrapperArgs}
  ''
