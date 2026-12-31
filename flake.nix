{
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "x86_64-darwin"
        "aarch64-darwin"
      ];
      forAllSystems =
        f:
        nixpkgs.lib.genAttrs systems (
          system:
          f (
            import nixpkgs {
              inherit system;
              overlays = [ self.overlays.default ];
            }
          )
        );
    in
    {
      overlays.default = final: prev: {
        # Build this checkout, not the tag that package.nix fetches: CI then tests the
        # commit in front of it, and a release cannot leave the nix build behind.
        pgbot = (final.callPackage ./package.nix { }).overrideAttrs (old: {
          src = final.lib.cleanSource self;
          version = "${old.version}-${self.shortRev or "dirty"}";
        });
      };

      packages = forAllSystems (pkgs: rec {
        pgbot = pkgs.pgbot;
        default = pgbot;
      });

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go_1_27
            golangci-lint
          ];
        };
      });
    };
}
