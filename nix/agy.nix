{ autoPatchelfHook, fetchurl, lib, stdenv }:
let
  version = "1.5.28";
  source = {
    x86_64-linux = {
      arch = "x64";
      sha256 = "b648a39bbab6d15c9b8516395cc59a14e39ae6c3ead23dc7f9d98cfe37371613";
    };
    aarch64-linux = {
      arch = "arm64";
      sha256 = "5080e164544c0fd2f94bb2734e8a510d93793f0d7f0a58e62e5b9542540d7479";
    };
  }.${stdenv.hostPlatform.system};
in
stdenv.mkDerivation {
  pname = "agy";
  inherit version;
  src = fetchurl {
    url = "https://github.com/google-antigravity/antigravity-cli/releases/download/${version}/agy_cli_linux_${source.arch}.tar.gz";
    inherit (source) sha256;
  };
  sourceRoot = ".";
  nativeBuildInputs = [ autoPatchelfHook ];
  buildInputs = [ stdenv.cc.cc.lib ];
  installPhase = ''
    install -Dm755 antigravity "$out/bin/agy"
  '';
  meta.license = lib.licenses.unfree;
}
