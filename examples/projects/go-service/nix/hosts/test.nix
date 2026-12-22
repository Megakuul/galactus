# Galactus target "test": a throwaway server agents deploy to while iterating.
{
  imports = [ ./hardware-placeholder.nix ];
  networking.hostName = "notes-test";
  # Reachable from the LAN for manual testing; prod sits behind a proxy.
  services.go-service = {
    address = "0.0.0.0";
    openFirewall = true;
  };
}
