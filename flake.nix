{
  description = "Continuum v3 remote execution client";
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  outputs = { nixpkgs, ... }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" "x86_64-darwin" "aarch64-darwin" ];
    in {
      packages = nixpkgs.lib.genAttrs systems (system:
        let pkgs = nixpkgs.legacyPackages.${system}; in {
          default = pkgs.buildGoModule {
            pname = "continuum-proxy";
            version = "3.0.0-dev";
            src = ./.;
            vendorHash = "sha256-ZjhG+cSm5S0PKZDmL3MNvA1VPi22nRrbOANiS/W9W+E=";
            subPackages = [ "cmd/continuum-proxy" "cmd/continuum-proxy-supervisor" ];
            ldflags = [ "-s" "-w" "-X main.version=3.0.0-dev" ];
            meta.mainProgram = "continuum-proxy";
          };
        });
    };
}
