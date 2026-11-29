#!/bin/bash
set -euxo pipefail

# Pinned tool versions. Bump kubectl with the k8s.io/api minor version in go.mod,
# helm with the release workflow, and kubebuilder with cliVersion in PROJECT.
KUBECTL_VERSION=v1.37.3
HELM_VERSION=v4.3.1
KUBEBUILDER_VERSION=v4.10.1
PREK_VERSION=v0.5.12

ARCH=$(go env GOARCH)

curl -fsSLo /usr/local/bin/kubectl "https://dl.k8s.io/release/$KUBECTL_VERSION/bin/linux/$ARCH/kubectl"
curl -fsSLo /usr/local/bin/kubebuilder \
  "https://github.com/kubernetes-sigs/kubebuilder/releases/download/$KUBEBUILDER_VERSION/kubebuilder_linux_$ARCH"
chmod +x /usr/local/bin/kubectl /usr/local/bin/kubebuilder

curl -fsSL "https://get.helm.sh/helm-$HELM_VERSION-linux-$ARCH.tar.gz" \
  | tar -xz --strip-components=1 -C /usr/local/bin "linux-$ARCH/helm"

curl -fsSL "https://github.com/j178/prek/releases/download/$PREK_VERSION/prek-$(uname -m)-unknown-linux-gnu.tar.gz" \
  | tar -xz --strip-components=1 -C /usr/local/bin

# make helm-rbac-check falls back to python3 when uv is absent. It needs PyYAML.
apt-get update
apt-get install -y --no-install-recommends python3-yaml
rm -rf /var/lib/apt/lists/*

# The host user owns the workspace, so git refuses it without this.
git config --global --add safe.directory "$PWD"
prek install

kubectl version --client
helm version
kubebuilder version
prek --version
go version
