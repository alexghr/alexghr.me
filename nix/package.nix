{
  lib,
  buildGo127Module,
  go_1_27,
  gcc,
}:
let
  version = lib.removeSuffix "\n" (builtins.readFile ../VERSION);
in
buildGo127Module rec {
  inherit version;

  pname = "server";
  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../VERSION
      ../go.mod
      ../go.sum
      ../cmd
      ../internal
    ];
  };
  vendorHash = "sha256-GQm6P0g0ikJuYuRRpsE6J9tlI/7CNGqV3RiLVjkVOZU=";
  env.CGO_ENABLED = "1";
  ldflags = [
    "-X github.com/alexghr/alexghr.me/internal/config.Version=${version}"
  ];
  buildInputs = [ gcc ];
  nativeCheckInputs = [ go_1_27 ];
  subPackages = [
    "cmd/server"
    "cmd/mkpost"
  ];
  checkPhase = ''
    runHook preCheck
    go vet ./...
    go test -parallel 8 ./...
    runHook postCheck
  '';
}
