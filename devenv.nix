{ pkgs, ... }:

{
  # operator/ uses go 1.26.0, service/ and sidecar/ use go 1.26.4.
  languages.go = {
    enable = true;
    package = pkgs.go_1_26;
  };

  packages = with pkgs; [
    gnumake
    # Shared across Mirror repos.
    vault-bin
    kubectl
    lefthook
    actionlint
  ];
}
