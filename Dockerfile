# Build the manager binary.
FROM golang:1.26 AS build

WORKDIR /workspace

# Cache module downloads.
COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ cmd/
COPY api/ api/
COPY internal/ internal/

# Build a static binary so it runs on a distroless static base.
ARG TARGETOS=linux
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /manager ./cmd

# Run on a minimal distroless base as an unprivileged user.
FROM gcr.io/distroless/static:nonroot
WORKDIR /
COPY --from=build /manager /manager
USER 65532:65532

ENTRYPOINT ["/manager"]
