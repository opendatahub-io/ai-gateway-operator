ARG GOLANG_VERSION=1.27

# Build the manager binary
FROM registry.access.redhat.com/ubi9/go-toolset:${GOLANG_VERSION} AS builder
ARG CGO_ENABLED=1
ARG GOEXPERIMENT=strictfipsruntime
ARG LDFLAGS=""
ARG GIT_COMMIT=""
ARG GIT_BRANCH=""
ARG GIT_REPO=""
ARG VERSION=""

USER 0
WORKDIR /workspace

# Copy the Go Modules manifests
COPY go.mod go.mod
COPY go.sum go.sum
# Cache deps before building and copying source so that we don't need to
# re-download as much and so that source changes don't invalidate our
# downloaded layer.
RUN go mod download

# Copy only the source and build inputs needed for the binary and manifests.
COPY Makefile Makefile
COPY api/ api/
COPY cmd/ cmd/
COPY internal/ internal/
COPY pkg/ pkg/
# only the sub-modules need to be copied here
COPY config/manifests/batchgateway/ config/manifests/batchgateway/
COPY config/manifests/maascontroller/ config/manifests/maascontroller/
COPY config/manifests/aigatewaycontroller/ config/manifests/aigatewaycontroller/
COPY config/manifests/aigrid/ config/manifests/aigrid/
COPY config/manifests/metering/ config/manifests/metering/
COPY config/component_metadata.yaml config/manifests/ai-gateway-operator/component_metadata.yaml

# Generated code and manifests come from the host (make container-prep).
# Only compile the manager binary inside the image.
RUN VERSION_PKG="github.com/opendatahub-io/ai-gateway-operator/pkg/version" && \
    if [ -z "${LDFLAGS}" ] && [ -n "${GIT_COMMIT}" ]; then \
      LDFLAGS="-X ${VERSION_PKG}.Version=${VERSION} -X ${VERSION_PKG}.Commit=${GIT_COMMIT} -X ${VERSION_PKG}.Branch=${GIT_BRANCH} -X ${VERSION_PKG}.Repo=${GIT_REPO}"; \
    fi && \
    CGO_ENABLED=${CGO_ENABLED} GOEXPERIMENT=${GOEXPERIMENT} GOOS=linux GOARCH=$(go env GOARCH) \
    make build-bin BIN_DIR=/workspace/bin BIN_NAME=manager LDFLAGS="${LDFLAGS}"

# Make manifests readable by any user (OpenShift assigns arbitrary UIDs)
RUN chmod -R a+rX config/manifests/

FROM registry.access.redhat.com/ubi9/ubi-minimal:latest
WORKDIR /
COPY --from=builder /workspace/bin/manager .
COPY --from=builder /workspace/config/manifests/ /manifests/
USER 65532:65532

ENTRYPOINT ["/manager"]
