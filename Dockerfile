FROM --platform=$BUILDPLATFORM golang:1.26.10-bookworm@sha256:5de7c99eb78ca5e515a4c340235d0955ec5964a5071c492c15503d7c267da473 AS source
WORKDIR /src
ENV GOTOOLCHAIN=local CGO_ENABLED=0
COPY sync/go.mod sync/go.sum ./
RUN go mod download && go mod verify
COPY sync/ ./

FROM source AS test
RUN go test ./...

FROM source AS build
ARG TARGETOS TARGETARCH
RUN --network=none GOOS="$TARGETOS" GOARCH="$TARGETARCH" \
    go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/ ./...

FROM scratch AS sync
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/sync /soukarr
USER 10001:10001
ENTRYPOINT ["/soukarr"]

FROM nginx:alpine@sha256:25a0ee122bb000ec1286aa01f6dd34c8e01fb1a2c730e723398c513093cdc2c8
COPY --from=sync /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=sync /soukarr /soukarr
COPY --from=build /out/serve /serve
COPY nginx/nginx.conf /etc/nginx/nginx.conf
COPY nginx/default.conf /etc/nginx/conf.d/default.conf
COPY www/ /usr/share/nginx/html/
EXPOSE 443
STOPSIGNAL SIGTERM
HEALTHCHECK --interval=30s --start-period=10s --timeout=3s \
    CMD /soukarr ready && nc -z 127.0.0.1 443
ENTRYPOINT ["/serve"]
