{ pkgs, buildEnv, callPackage, writeShellScriptBin, vendorOnly ? false }:
let
  agy = callPackage ./agy.nix { };
  hooks = ../hooks;
  # The runner has already created a sandbox. HOME is this session's seat,
  # even when the working directory is a separate project checkout.
  harness = name: package: writeShellScriptBin name ''
    # The runner passes a minimal environment. Use the same shell and
    # trust roots on native Linux and in the container, even inside bwrap.
    export SHELL=${pkgs.bashInteractive}/bin/bash
    export SSL_CERT_FILE=${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt
    export CONTINUUM_HOOKS=${hooks}
    program=${package}/bin/${name}
    name=${name}
    ${builtins.readFile ../wrappers/harness.sh}
  '';
in
buildEnv {
  name = if vendorOnly then "continuum-proxy-vendors" else "continuum-proxy-profile";
  pathsToLink = [ "/bin" "/etc/ssl" ];
  paths = with pkgs; if vendorOnly then [
    (harness "claude" claude-code)
    (harness "agy" agy)
  ] else [
    bubblewrap git mutagen ripgrep socat tini jq curl openssh rsync
    coreutils bashInteractive zsh nodejs cacert procps gnugrep gnused
    gnutar gzip findutils diffutils which rtk
    (harness "pi" pi-coding-agent)
    (harness "vibe" mistral-vibe)
  ];
}
