{
  description = "Continuum proxy tools and NixOS Docker base";
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs = { nixpkgs, ... }: {
    packages = nixpkgs.lib.genAttrs [ "x86_64-linux" "aarch64-linux" ] (system:
      let
        pkgs = import nixpkgs { inherit system; };
        profile = pkgs.callPackage ./nix/profile.nix { };
        localPkgs = import nixpkgs {
          inherit system;
          config.allowUnfreePredicate = pkg:
            builtins.elem (nixpkgs.lib.getName pkg) [ "agy" "claude-code" ];
        };
        vendors = localPkgs.callPackage ./nix/profile.nix { vendorOnly = true; };
      in {
        # Only these two outputs go into caches or published images.
        proxy-profile = profile;
        proxy-image = import ./image/base.nix { inherit nixpkgs pkgs profile system; };

        # Build on the user's machine. Never distribute these closures.
        proxy-vendors = vendors;
        proxy-local = pkgs.buildEnv {
          name = "continuum-proxy-local";
          paths = [ profile vendors ];
        };
      });
  };
}
