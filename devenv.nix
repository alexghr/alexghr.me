{
  pkgs,
  lib,
  config,
  inputs,
  ...
}:
{
  profiles = {
    # load development packages just for development in order to make the closure smaller in CI
    dev.module =
      { pkgs, ... }:
      {
        languages.go = {
          enable = true;
          package = pkgs.go_1_27;
        };

        packages = [
          pkgs.git
          pkgs.gh
          pkgs.gcc
          pkgs.sqlite
          pkgs.watchexec
          pkgs.vscode-langservers-extracted
          pkgs.yaml-language-server
        ];

        scripts.p-dev = {
          exec = ''
            # just dev passwords
            export ADMIN_PASS="JDJhJDEwJGFUNVpoN3k2MkU3ejQyZ1c3NjI4ZGVueFVuWU93Lnp5U1g1MVVINXV5VlhrSFJIcXBDcXBx"
            export DRAFT_PASS="JDJhJDEwJHEzLk4yQVc1dU1mQmxxbjhjWVo5dE8uNzY2MzdNa1lySTZZaWZ6VnhtL1pKSnhaUWNLaWQu"
            export MCP_TOKEN="dev-mcp-token"
            watchexec -e go -r -n -- go run \
              "-ldflags=-X github.com/alexghr/alexghr.me/internal/config.Debug=true" \
              ./cmd/server
          '';
          packages = [ pkgs.watchexec ];
        };

        git-hooks.hooks = {
          format = {
            enable = true;
            name = "Check formatting";
            entry = "${config.scripts.p-fmt.scriptPackage}/bin/p-fmt --check";
            files = "\\.(nix|go)$";
            pass_filenames = false;
          };
        };
      };
    ci.module = { pkgs, ... }: {
      # languages.go.enable brings in a bunch of tools which don't matter in CI (e.g. gopls)
      packages = [
        pkgs.go_1_27
        pkgs.gcc
      ];
      env.GOTOOLCHAIN = "local";
    };
  };

  scripts = {
    p-fmt = {
      packages = [
        pkgs.git
        pkgs.findutils
        pkgs.nixfmt
        pkgs.go_1_27
      ];
      exec = ''
        set -euo pipefail

        if [[ $# -eq 0 ]]; then
          git ls-files -z '*.nix' | xargs -0 -r nixfmt
          git ls-files -z '*.go' | xargs -0 -r gofmt -w
          exit 0
        fi
        if [[ $# -ne 1 || "$1" != --check ]]; then
          printf 'Usage: p-fmt [--check]\n' >&2
          exit 2
        fi

        git ls-files -z '*.nix' | xargs -0 -r nixfmt --check
        unformatted=$(git ls-files -z '*.go' | xargs -0 -r gofmt -l)
        if [[ -n "$unformatted" ]]; then
          printf 'Go files need formatting:\n%s\n' "$unformatted" >&2
          exit 1
        fi
      '';
    };

    p-build.exec = ''
      go build ./cmd/server
    '';

    p-test.exec = ''
      go test ./...
    '';

    p-lint.exec = ''
      go vet ./...
    '';

    p-ci.exec = ''
      set -euo pipefail

      p-fmt --check
      p-lint
      p-test
      p-build
    '';

  };

  outputs = {
    server = pkgs.callPackage ./nix/package.nix { };
  };
}
