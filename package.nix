{
  lib,
  buildGoModule,
  fetchFromGitHub,
  go_1_27,
}:
(buildGoModule.override { go = go_1_27; }) (finalAttrs: {
  pname = "pgbot";
  version = "0.13.0";

  src = fetchFromGitHub {
    owner = "pgrundev";
    repo = "pgbot";
    tag = "v${finalAttrs.version}";
    hash = "sha256-vETWlCikl6Be19Ld6gZnf6pqnvNwnI18wdIxD3snLhE=";
  };

  vendorHash = "sha256-9Nftl255rKXmmzKrTp74poc84ljpqPj/ydXyHYSkqrA=";

  subPackages = [ "cmd/pgbot" ];

  env.CGO_ENABLED = "0";

  ldflags = [
    "-X main.version=${finalAttrs.version}"
  ];

  doCheck = true;

  meta = {
    description = "In-database observability for PostgreSQL";
    longDescription = ''
      pgbot is a read-only PostgreSQL observability CLI. A single static
      binary connects with a read-only role, reads Postgres's own
      statistics views, and prints findings-first health reports plus
      diffs against previous runs. No agent, no external service, no
      write privilege anywhere in the path.
    '';
    homepage = "https://github.com/pgrundev/pgbot";
    changelog = "https://github.com/pgrundev/pgbot/releases/tag/v${finalAttrs.version}";
    license = lib.licenses.asl20;
    mainProgram = "pgbot";
  };
})
