############# builder
FROM --platform=$BUILDPLATFORM golang:1.27.4@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS builder
ARG TARGETARCH

WORKDIR /go/src/github.com/gardener/gardener-extension-networking-calico

# cache deps before building and copying source so that we don't need to re-download as much
# and so that source changes don't invalidate our downloaded layer
COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG EFFECTIVE_VERSION

# Cross-compile natively on the build platform instead of running the toolchain under emulation.
# 'go install' places cross-compiled binaries in /go/bin/<goos>_<goarch>/ (and directly in /go/bin/ when
# target == host), so collect them in /out to get a stable path for the COPY steps below.
RUN GOOS=linux GOARCH=$TARGETARCH make install EFFECTIVE_VERSION=$EFFECTIVE_VERSION \
 && mkdir /out \
 && find /go/bin -type f -exec cp {} /out/ \;

############# gardener-extension-networking-calico
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS gardener-extension-networking-calico
WORKDIR /

COPY --from=builder /out/gardener-extension-networking-calico /gardener-extension-networking-calico
ENTRYPOINT ["/gardener-extension-networking-calico"]

############# gardener-extension-admission-calico
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS gardener-extension-admission-calico
WORKDIR /

COPY --from=builder /out/gardener-extension-admission-calico /gardener-extension-admission-calico
ENTRYPOINT ["/gardener-extension-admission-calico"]

############# cni-plugins-builder
FROM --platform=$BUILDPLATFORM golang:1.27.4@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS cni-plugins-builder
ARG TARGETARCH
ARG CNI_PLUGINS_VERSION=v1.10.0
ARG CNI_PLUGINS_SHA256_AMD64=ce8603d6a1bd448efba5bd6dc44f38dce349f821aa57e1bb354b52628ebf1853
ARG CNI_PLUGINS_SHA256_ARM64=4f25d7f136be368746185fba6557d799cf3e1890f7556d450744ea20d300d68c
WORKDIR /
RUN mkdir -p /usr/src/cni/bin && \
    case "${TARGETARCH}" in \
      amd64) CNI_PLUGINS_SHA256="${CNI_PLUGINS_SHA256_AMD64}" ;; \
      arm64) CNI_PLUGINS_SHA256="${CNI_PLUGINS_SHA256_ARM64}" ;; \
      *) echo "unsupported architecture: ${TARGETARCH}" && exit 1 ;; \
    esac && \
    curl -L -O "https://github.com/containernetworking/plugins/releases/download/${CNI_PLUGINS_VERSION}/cni-plugins-linux-${TARGETARCH}-${CNI_PLUGINS_VERSION}.tgz" && \
    echo "${CNI_PLUGINS_SHA256}  cni-plugins-linux-${TARGETARCH}-${CNI_PLUGINS_VERSION}.tgz" | sha256sum -c && \
    tar -xvf "cni-plugins-linux-${TARGETARCH}-${CNI_PLUGINS_VERSION}.tgz" -C /usr/src/cni/bin/ && \
    echo done
############# cni-plugins
FROM alpine:3.25.0@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc AS cni-plugins
WORKDIR /
LABEL io.k8s.display-name="Container Network Plugins"

COPY --from=cni-plugins-builder /usr/src/cni/bin/* /usr/src/cni/bin/
