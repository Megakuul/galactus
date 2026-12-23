# The command that turns a machine reachable over SSH into a fleet, cluster
# or deployment machine: it writes the machine's local flake from dataplane/
# and hands it to nixos-anywhere. docs/machines.md.
{
  lib,
  writeShellApplication,
  coreutils,
  gnused,
  jq,
  nix,
  nixos-anywhere,
  openssh,
  role, # "fleet", "cluster" or "deployment"
}:

let
  name = "install-${role}-machine";
in
writeShellApplication {
  inherit name;
  meta.description = "Install NixOS as a Galactus ${role} machine over SSH";
  runtimeInputs = [
    coreutils
    gnused
    jq
    nix
    nixos-anywhere
    openssh
  ];
  text = ''
    role=${role}
    name=${name}
    template=${../dataplane}/${role}
    release=${lib.trivial.release}
  ''
  + builtins.readFile ./install-machine.sh;
}
