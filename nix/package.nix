{
  lib,
  buildGoModule,
  go,
  gcc,
}:
let
  version = lib.removeSuffix "\n" (builtins.readFile ../VERSION);
in
buildGoModule rec {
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
  vendorHash = "sha256-+8heh8pbfRG7or7rsjvC2suwNYSDEW9fkYoNpmsobu0=";
  env.CGO_ENABLED = "1";
  ldflags = [
    "-X github.com/alexghr/alexghr.me/internal/config.Version=${version}"
  ];
  buildInputs = [ gcc ];
  nativeCheckInputs = [ go ];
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
