{
  description = "Continuum proxy tools and NixOS Docker base";
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs = { nixpkgs, ... }: {
    packages = nixpkgs.lib.genAttrs [ "x86_64-linux" "aarch64-linux" ] (system:
      let
        pkgs = import nixpkgs { inherit system; };
        profile = pkgs.callPackage ./nix/profile.nix { };
      in {
        proxy-profile = profile;
        proxy-image = import ./image/base.nix { inherit nixpkgs pkgs profile system; };
      });
  };
}
