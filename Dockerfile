FROM --platform=$BUILDPLATFORM golang:1.27.4 AS build
ARG TARGETARCH
ARG TARGETVARIANT
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

# Build the process_exporter command inside the container.
RUN if [ "$TARGETARCH" = arm ]; then export GOARM="${TARGETVARIANT#v}"; fi \
    && GOARCH="$TARGETARCH" make build

FROM scratch
LABEL org.opencontainers.image.licenses="MIT AND Apache-2.0 AND BSD-3-Clause"

COPY --from=build /src/process_exporter /bin/process_exporter
COPY LICENSE THIRD_PARTY_NOTICES /usr/share/licenses/process_exporter/

# Run the process_exporter command by default when the container starts.
ENTRYPOINT ["/bin/process_exporter"]

# Document that the service listens on port 9256.
EXPOSE 9256
