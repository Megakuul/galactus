# A rescue system for the rollout test (cmd/galactus-node/rollout_test.go):
# the NixOS installer booted from memory, as a provider's rescue system is.
# The SSH key that may log in comes from QEMU (fw_cfg opt/key), so that the
# image is built once and no key is in it.
{ nixpkgs }:
let
  system = nixpkgs.lib.nixosSystem {
    modules = [
      "${nixpkgs}/nixos/modules/installer/netboot/netboot-minimal.nix"
      (
        { pkgs, ... }:
        {
          nixpkgs.hostPlatform = "x86_64-linux";
          networking.hostName = "rescue";
          boot.kernelModules = [ "qemu_fw_cfg" ];
          systemd.services.test-key = {
            wantedBy = [ "multi-user.target" ];
            before = [ "sshd.service" ];
            serviceConfig.Type = "oneshot";
            script = ''
              ${pkgs.kmod}/bin/modprobe qemu_fw_cfg
              install -d -m 0700 /root/.ssh
              cat /sys/firmware/qemu_fw_cfg/by_name/opt/key/raw > /root/.ssh/authorized_keys
            '';
          };
          system.stateVersion = "27.05";
        }
      )
    ];
  };
  build = system.config.system.build;
in
system.pkgs.runCommand "rescue" { nativeBuildInputs = [ system.pkgs.cpio ]; } ''
  mkdir $out
  ln -s ${build.kernel}/bzImage $out/kernel
  # build.netbootRamdisk would be this, but does not build with the nixpkgs
  # of 2026-12 (makeInitrdNG and its helper disagree about "symlinks").
  cp ${build.initialRamdisk}/initrd $out/initrd
  chmod +w $out/initrd
  truncate -s %4 $out/initrd
  mkdir root
  cp ${build.squashfsStore} root/nix-store.squashfs
  (cd root && echo nix-store.squashfs | cpio --quiet -o -H newc) >> $out/initrd
  echo "init=${build.toplevel}/init ${toString system.config.boot.kernelParams} console=ttyS0" > $out/cmdline
''
