# Builds the flac-hashd server image. The binary is static and the final
# image holds only it and the CA certificates, for Postgres over TLS.
FROM docker.io/library/golang:1.27-alpine AS build
# Marks the untagged build-stage image, so scripts/e2e.sh can remove it.
LABEL org.codewithma.flac-hash.stage=build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/flac-hashd ./cmd/flac-hashd

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/flac-hashd /flac-hashd
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/flac-hashd"]
CMD ["serve"]
