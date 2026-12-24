# A rescue system for the rollout test (cmd/galactus-node/rollout_test.go):
# the NixOS installer booted from memory, as a provider's rescue system is.
# The SSH key that may log in comes from QEMU (fw_cfg opt/key), so that the
# image is built once and no key is in it.
#
# With `server` it is what a rented server runs instead: not an installer, so
# nixos-anywhere has to start its own in its place, with sshd on port 2222 and
# the keys of root and of nixos (who may use sudo) where only this sshd looks.
{
  nixpkgs,
  server ? false,
}:
let
  system = nixpkgs.lib.nixosSystem {
    modules = [
      "${nixpkgs}/nixos/modules/installer/netboot/netboot-minimal.nix"
      (
        { lib, pkgs, ... }:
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
              key=/sys/firmware/qemu_fw_cfg/by_name/opt/key/raw
            ''
            + (
              if server then
                ''
                  install -d -m 0755 /srv/ssh-keys
                  cat $key > /srv/ssh-keys/root
                  cat $key > /srv/ssh-keys/nixos
                  chmod 0644 /srv/ssh-keys/*
                ''
              else
                ''
                  install -d -m 0700 /root/.ssh
                  cat $key > /root/.ssh/authorized_keys
                ''
            );
          };
          system.stateVersion = "27.05";
        }
      )
      (
        { lib, pkgs, ... }:
        lib.mkIf server {
          system.nixos.variant_id = lib.mkForce "server";
          environment.systemPackages = [ pkgs.cpio ];
          services.journald.settings.Journal.ForwardToConsole = true;
          services.openssh.ports = [ 2222 ];
          # Not the address QEMU's DHCP server gives, and the only one the
          # test reaches: whoever forgets it is gone.
          networking.useDHCP = lib.mkForce false;
          networking.networkmanager.enable = lib.mkForce false;
          networking.usePredictableInterfaceNames = false;
          networking.interfaces.eth0.ipv4.addresses = [
            {
              address = "10.0.2.77";
              prefixLength = 24;
            }
          ];
          networking.defaultGateway = "10.0.2.2";
          networking.nameservers = [ "10.0.2.3" ];
          services.openssh.authorizedKeysFiles = lib.mkForce [ "/srv/ssh-keys/%u" ];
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
