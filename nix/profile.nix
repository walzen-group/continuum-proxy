{ pkgs, buildEnv, callPackage, writeShellScriptBin, vendorOnly ? false }:
let
  agy = callPackage ./agy.nix { };
  hooks = ../hooks;
  # The runner has already created a sandbox. HOME is this session's seat,
  # even when the working directory is a separate project checkout.
  harness = name: package: writeShellScriptBin name ''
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
