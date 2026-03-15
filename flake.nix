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
      in
      {
        packages.default = (pkgs.buildGoModule.override { go = pkgs.go_1_26; }) {
          pname = "tstream";
          version = "0.1.0";
          src = ./.;
          vendorHash = "sha256-PwPLZ3EfehVX4nG/jqaF1PggmvZyvRQkDYIi5Sa6Lfk=";

          nativeBuildInputs = [ pkgs.makeWrapper ];

          postInstall = ''
            wrapProgram $out/bin/tstream \
              --prefix PATH : ${pkgs.lib.makeBinPath [ pkgs.ffmpeg ]}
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
            ffmpeg
          ];
        };
      }
    );
}
