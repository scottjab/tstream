{
  description = "tstream - Twitch-like streaming on your Tailnet";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs = { self, nixpkgs, flake-utils }:
    flake-utils.lib.eachDefaultSystem (system:
      let
        pkgs = nixpkgs.legacyPackages.${system};
        isLinux = pkgs.stdenv.hostPlatform.isLinux;
        isDarwin = pkgs.stdenv.hostPlatform.isDarwin;

        # ffmpeg with full hardware encode/decode support.
        # Linux:  VAAPI (Intel/AMD), NVENC/NVDEC/CUVID (NVIDIA), VPL/QSV (Intel)
        # macOS:  VideoToolbox (Apple Silicon & Intel)
        ffmpegFull = pkgs.ffmpeg.override ({
          withVpl = isLinux;       # Intel Quick Sync (VPL replaces libmfx)
        } // pkgs.lib.optionalAttrs isLinux {
          withVaapi = true;        # Intel/AMD VAAPI (encode + decode)
          withVdpau = true;        # NVIDIA VDPAU (decode)
          withNvenc = true;        # NVIDIA NVENC (encode) + NVDEC (decode) via nv-codec-headers
        });
      in
      {
        packages.default = (pkgs.buildGoModule.override { go = pkgs.go_1_26; }) {
          pname = "tstream";
          version = "0.1.0";
          src = ./.;
          vendorHash = "sha256-8RhXFpMSeXgPwp50Ylhnvllm6R9hLxOARZACzM8l5oU=";
          subPackages = [ "cmd/tstream" ];

          env.CGO_ENABLED = "1";
          nativeBuildInputs = [ pkgs.makeWrapper pkgs.pkg-config ];
          buildInputs = [ ffmpegFull ]
            ++ pkgs.lib.optionals isDarwin (with pkgs.darwin.apple_sdk.frameworks; [
              AudioToolbox CoreMedia CoreVideo VideoToolbox
            ]);

          postInstall = ''
            wrapProgram $out/bin/tstream \
              --prefix PATH : ${pkgs.lib.makeBinPath [ ffmpegFull ]} \
              ${pkgs.lib.optionalString isLinux ''--prefix LD_LIBRARY_PATH : "${pkgs.addDriverRunpath.driverLink}/lib"''}
          '';

          meta = with pkgs.lib; {
            description = "Twitch-like streaming on your Tailnet";
            license = licenses.mit;
          };
        };

        devShells.default = pkgs.mkShell {
          buildInputs = with pkgs; [
            go_1_26
            gopls
            gotools
            pkg-config
          ] ++ [ ffmpegFull ]
            ++ pkgs.lib.optionals isDarwin (with pkgs.darwin.apple_sdk.frameworks; [
              AudioToolbox CoreMedia CoreVideo VideoToolbox
            ]);

          CGO_ENABLED = "1";
        } // pkgs.lib.optionalAttrs isLinux {
          LD_LIBRARY_PATH = "${pkgs.addDriverRunpath.driverLink}/lib";
        };
      }
    );
}
