# Shared tools only. The proxy installs each client on first use.
{ pkgs, buildEnv }:
buildEnv {
  name = "continuum-proxy-profile";
  pathsToLink = [ "/bin" "/lib" "/etc/ssl" "/share" ];
  ignoreCollisions = true;
  paths = with pkgs; [
    bubblewrap git mutagen ripgrep fd socat tini jq curl openssh rsync
    coreutils bashInteractive zsh nodejs cacert procps gnugrep gnused
    gnutar gzip findutils diffutils which rtk
    nix-ld glibc.out stdenv.cc.cc.lib zlib.out openssl.out alsa-lib.out curl.out
  ];
  postBuild = ''
    mkdir -p "$out/share/continuum-proxy"
    ln -s ${../hooks} "$out/share/continuum-proxy/hooks"
    ln -s ${pkgs.stdenv.cc.bintools.dynamicLinker} "$out/lib/continuum-ld.so"
  '';
}
