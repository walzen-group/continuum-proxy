FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY protocol ./protocol
RUN go mod download
COPY internal ./internal
COPY cmd ./cmd
ARG TARGETARCH
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /out/ ./cmd/...

FROM node:24-bookworm-slim
ARG PASEO_VERSION=0.22.4
RUN apt-get update && apt-get install -y --no-install-recommends tini bubblewrap ca-certificates git openssh-client python3 build-essential && rm -rf /var/lib/apt/lists/* \
    && timeout 300s npm install -g "@getpaseo/cli@$PASEO_VERSION" && timeout 20s paseo --version \
    && mkdir -p /var/lib/continuum-proxy && chown node:node /var/lib/continuum-proxy
COPY --from=build /out/ /usr/local/bin/
ENV CONTINUUM_PROXY_ROOT=/var/lib/continuum-proxy
ENV PATH=/var/lib/continuum-proxy/bin:$PATH
USER node
WORKDIR /var/lib/continuum-proxy
VOLUME ["/var/lib/continuum-proxy"]
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/continuum-proxy-supervisor"]
CMD ["--binary", "/usr/local/bin/continuum-proxy"]
