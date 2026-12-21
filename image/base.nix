{ nixpkgs, pkgs, profile, system }:
let
  os = nixpkgs.lib.nixosSystem {
    inherit system;
    modules = [
      "${nixpkgs}/nixos/modules/virtualisation/docker-image.nix"
      {
        system.stateVersion = "26.05";
        system.installer.channel.enable = false;
        documentation.enable = false;
        environment.systemPackages = [ profile ];
        system.extraDependencies = [ profile pkgs.cacert ];
      }
    ];
  };
  # The module normally expects systemd to run /init. With tini as PID 1
  # the shell, runtime profile, user and trust roots must already exist.
  base = os.config.system.build.tarball;
in
base.overrideAttrs (old: {
  extraCommands = pkgs.writeShellScript "prepare-proxy-rootfs" ''
    set -eu
    ${old.extraCommands}
    mkdir -p bin usr/bin run/current-system etc/ssl/certs tmp
    # The tarball builder copies the NixOS bin directory with its store
    # permissions. Only the staging copy needs to accept the shell link.
    chmod u+w bin
    chmod 1777 tmp
    loader=${if system == "aarch64-linux" then "lib/ld-linux-aarch64.so.1" else "lib64/ld-linux-x86-64.so.2"}
    mkdir -p "$(dirname "$loader")"
    ln -s ${profile}/bin/nix-ld "$loader"
    ln -s ${profile} run/current-system/sw
    ln -s ${profile}/bin/bash bin/sh
    ln -s ${profile}/bin/env usr/bin/env
    ln -s ${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt etc/ssl/certs/ca-bundle.crt
    ln -s ca-bundle.crt etc/ssl/certs/ca-certificates.crt
    printf '%s\n' 'root:x:0:0:root:/root:/bin/sh' \
      'proxy:x:1000:1000:proxy:/var/lib/continuum-proxy:/bin/sh' >etc/passwd
    printf '%s\n' 'root:x:0:' 'proxy:x:1000:' >etc/group
  '';
  # Keep the module's closure and layout, but spend less CI time compressing.
  compressCommand = "gzip -1";
  extension = ".gz";
})
