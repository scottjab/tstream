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

        # ffmpeg with hardware encoding support on all platforms.
        ffmpegFull = pkgs.ffmpeg.override ({
          withVpl = false;
        } // pkgs.lib.optionalAttrs isLinux {
          withVaapi = true;    # Intel/AMD VAAPI
          withVdpau = true;    # NVIDIA VDPAU
          withNvenc = true;    # NVIDIA NVENC (via nv-codec-headers)
        });
      in
      {
        packages.default = (pkgs.buildGoModule.override { go = pkgs.go_1_26; }) {
          pname = "tstream";
          version = "0.1.0";
          src = ./.;
          vendorHash = "sha256-4zXnN5NbPUfBCbmr90BzEpe4GFCN26KXydjIzPYIG78=";
          subPackages = [ "cmd/tstream" ];

          nativeBuildInputs = [ pkgs.makeWrapper ];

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
          ] ++ [ ffmpegFull ];
        } // pkgs.lib.optionalAttrs isLinux {
          LD_LIBRARY_PATH = "${pkgs.addDriverRunpath.driverLink}/lib";
        };
      }
    );
}
