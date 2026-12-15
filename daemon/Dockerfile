# syntax=docker/dockerfile:1

FROM golang:1.24-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/camd ./cmd/camd

FROM scratch
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /out/camd /camd

ENV CAM_ADDR=":47831"
ENV CAM_DATA_DIR="/data"
EXPOSE 47831
VOLUME ["/data"]

USER 65532:65532
ENTRYPOINT ["/camd"]
