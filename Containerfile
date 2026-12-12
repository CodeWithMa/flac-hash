FROM docker.io/library/golang:1.27-alpine AS build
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
