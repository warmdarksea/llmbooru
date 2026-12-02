# llmbooru, for nix: the booru, and the fleet of models it asks.
#
#   nix-build -A llmbooru           # the booru, this machine's binary
#   nix-build -A release            # linux-amd64 + windows-amd64 zips (binary + classify.toml), SHA256SUMS
#   nix-build -A tests              # unit tests, the booru's linux and windows (wine) end-to-end checks
#   nix-build -A fleet.timeshare-toml   # the models, as a gpu-timeshare config (nix-only: cuda wheels)
#   nix-shell                       # go, gopls, wine, sqlite
#
# The booru is static Go with cgo off: no libc, no libsqlite3, nothing from
# the host, so the windows and arm64 binaries are cross-compiled from here.
# `llmbooru classify` asks any OpenAI-compatible server (gpu-timeshare
# with the fleet, or a hosted API); the fleet is nix-only (fleet/).
{
  system ? builtins.currentSystem,
  # pinned: the engine (cuda wheels, patched at build time) was built and
  # run on a real card against exactly this nixpkgs
  pkgs ? import (builtins.fetchTarball {
    url = "https://releases.nixos.org/nixpkgs/nixpkgs-26.11pre1107841.9d3b8db48266/nixexprs.tar.zst";
    sha256 = "sha256-WqewjvVjGQ1yhAvxeZW7IKoIT08vUNfyaeZewOwyYxg=";
  }) { inherit system; config = { }; overlays = [ ]; },
  # the model fetcher (nornpkgs' lib.fetchHuggingFace, which takes pkgs as
  # an argument); by default from the nornpkgs revision the models were
  # first fetched with, so their store paths stay the same
  fetchHuggingFace ?
    (import "${builtins.fetchTarball {
      url = "https://github.com/warmdarksea/nornpkgs/archive/a71bf3010cc0284b8937de3b6f7b0c570e065b2a.tar.gz";
      sha256 = "sha256-IqfYXTo7g//eVjRRsLDOmViy3D+KsN/c9kafH3PdQNM=";
    }}/lib/models.nix" pkgs).fetchHuggingFace,
}:
let
  inherit (pkgs) lib;
  version = "0.1.0";

  # only what the go build reads, so editing this file rebuilds nothing
  src = lib.fileset.toSource {
    root = ./.;
    # the go code and what it embeds (style.css, classify.toml, the schema)
    fileset = lib.fileset.unions [ ./go.mod ./go.sum ./cmd ./internal ./test ];
  };
  vendorHash = "sha256-+D9ovT30kAek/KRjZ5EwV4jeQm7hEKbefBsCWAxGbnE=";

  # the module cache, fetched once (a fixed-output derivation): every
  # target below builds from it offline
  vendor =
    (pkgs.buildGoModule {
      pname = "llmbooru";
      inherit version src vendorHash;
    }).goModules;

  goEnv = ''
    export HOME=$TMPDIR GOCACHE=$TMPDIR/go-cache GOPATH=$TMPDIR/go
    export GOFLAGS="-mod=vendor -trimpath" GOPROXY=off CGO_ENABLED=0
    cp -r ${vendor} vendor
    chmod -R u+w vendor
  '';

  # one binary. brand is the name in the page header and the log lines;
  # name is the file's.
  build =
    {
      goos,
      goarch,
      brand ? "llmbooru",
      name ? brand,
    }:
    let
      exe = name + lib.optionalString (goos == "windows") ".exe";
    in
    pkgs.stdenvNoCC.mkDerivation {
      pname = "${name}-${goos}-${goarch}";
      inherit version src;
      nativeBuildInputs = [ pkgs.go ];
      dontConfigure = true;
      buildPhase = ''
        runHook preBuild
        ${goEnv}
        GOOS=${goos} GOARCH=${goarch} go build \
          -ldflags "-s -w -buildid= -X llmbooru/internal/cli.Version=${version} -X llmbooru/internal/cli.Brand=${brand}" \
          -o $out/bin/${exe} ./cmd/llmbooru
        runHook postBuild
      '';
      dontInstall = true;
      dontFixup = true; # nothing to patch: there is no interpreter or rpath
      passthru = { inherit exe; };
      meta = {
        description = "a booru over an image recognition sqlite db";
        mainProgram = name;
        platforms = lib.platforms.all;
      };
    };

  targets = {
    linux-amd64 = build { goos = "linux"; goarch = "amd64"; };
    linux-arm64 = build { goos = "linux"; goarch = "arm64"; };
    windows-amd64 = build { goos = "windows"; goarch = "amd64"; };
    windows-arm64 = build { goos = "windows"; goarch = "arm64"; };
  };

  fleet = import ./fleet {
    inherit pkgs fetchHuggingFace;
  };

  native = build {
    goos = pkgs.go.GOOS;
    goarch = pkgs.go.GOARCH;
  };

  # the end-to-end tester, for this machine
  llmcheck = pkgs.stdenvNoCC.mkDerivation {
    pname = "llmcheck";
    inherit version src;
    nativeBuildInputs = [ pkgs.go ];
    buildPhase = ''
      ${goEnv}
      go build -o $out/bin/llmcheck ./test/llmcheck
    '';
    dontInstall = true;
    dontFixup = true;
  };

  check =
    name: script:
    pkgs.runCommand "llmbooru-test-${name}" { nativeBuildInputs = [ llmcheck ]; } ''
      export HOME=$TMPDIR
      ${script}
      touch $out
    '';

  tests = lib.filterAttrs (_: v: v != null) {
    unit = pkgs.stdenvNoCC.mkDerivation {
      name = "llmbooru-test-unit";
      inherit src;
      nativeBuildInputs = [ pkgs.go ];
      buildPhase = ''
        ${goEnv}
        go vet ./...
        go test ./...
        test -z "$(gofmt -l $(find . -name '*.go' -not -path './vendor/*'))"
      '';
      installPhase = "touch $out";
    };

    # the static binary, really static: no interpreter, no needed libraries
    static = check "static" ''
      ${pkgs.file}/bin/file ${targets.linux-amd64}/bin/llmbooru | tee /dev/stderr | grep -q 'statically linked'
      ! ${pkgs.binutils-unwrapped}/bin/readelf -d ${targets.linux-amd64}/bin/llmbooru | grep -q NEEDED
    '';

    linux = check "linux" "llmcheck -bin ${native}/bin/llmbooru";

    # the windows exe under wine: paths go in as Z:\..., and everything
    # the linux check asserts must hold there too
    windows =
      if pkgs.stdenv.hostPlatform.system == "x86_64-linux" then
        check "windows" ''
          export WINEPREFIX=$TMPDIR/wine WINEDEBUG=-all WINEDLLOVERRIDES="mscoree,mshtml,winemenubuilder.exe=d"
          export PATH=${pkgs.wineWow64Packages.stable}/bin:$PATH
          wineboot -i >/dev/null 2>&1 || true
          llmcheck -bin ${targets.windows-amd64}/bin/llmbooru.exe -wrap wine -winpaths
          wineserver -k || true
        ''
      else
        null;
  };

  # what a release ships: per target, a zip of one directory holding the
  # static binary and classify.toml (the built-in config, to edit and pass
  # as --config), and SHA256SUMS over the zips. Fixed timestamps and no
  # extra attributes, so the same source makes the same zips.
  releaseTargets = { inherit (targets) linux-amd64 windows-amd64; };
  release = pkgs.runCommand "llmbooru-${version}" { nativeBuildInputs = [ pkgs.zip ]; } ''
    mkdir -p $out
    ${lib.concatStrings (
      lib.mapAttrsToList (target: drv: ''
        dir=llmbooru-${version}-${target}
        mkdir $dir
        cp ${drv}/bin/${drv.exe} $dir/${drv.exe}
        cp ${./internal/classify/classify.toml} $dir/classify.toml
        chmod 755 $dir/${drv.exe}
        chmod 644 $dir/classify.toml
        touch -d @315532800 $dir $dir/*
        zip -X -D -9 $out/$dir.zip $dir/${drv.exe} $dir/classify.toml
      '') releaseTargets
    )}
    cd $out && sha256sum *.zip > SHA256SUMS
  '';
in
# linux-amd64, linux-arm64, windows-amd64, windows-arm64: one binary each
targets
// {
  inherit
    build
    fleet
    release
    llmcheck
    vendor
    version
    ;
  llmbooru = native;
  inherit (fleet) vllm-env lock-engine;
  tests = tests // {
    all = pkgs.linkFarm "llmbooru-tests" (lib.mapAttrs (_: t: t) tests);
  };
  shell = pkgs.mkShell {
    packages = [
      pkgs.go
      pkgs.gopls
      pkgs.gotools
      pkgs.sqlite
      pkgs.curl
      pkgs.wineWow64Packages.stable
    ];
    CGO_ENABLED = "0";
    WINEDEBUG = "-all";
  };
}
