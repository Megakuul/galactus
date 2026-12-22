# Galactus target "prod": real data. The service listens on localhost only;
# put a reverse proxy with TLS (services.caddy or services.nginx) in front.
{
  imports = [ ./hardware-placeholder.nix ];
  networking.hostName = "notes-prod";
}
