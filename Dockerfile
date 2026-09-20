FROM golang:1.24-alpine AS build
WORKDIR /src
RUN apk add --no-cache git ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mailboxboy ./cmd/mailboxboy

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata wget \
	&& adduser -D -u 1000 mailboxboy
COPY --from=build /out/mailboxboy /usr/local/bin/mailboxboy
USER mailboxboy
ENV MAILBOXBOY_CONFIG_DIR=/config \
	MAILBOXBOY_DATA_DIR=/data \
	MAILBOXBOY_LISTEN=:8080 \
	MAILBOXBOY_POLL=5s
EXPOSE 8080
VOLUME ["/config", "/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
	CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null || exit 1
ENTRYPOINT ["/usr/local/bin/mailboxboy"]
CMD ["serve"]
