FROM golang:1.24-alpine AS build
WORKDIR /src
RUN apk add --no-cache git ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mailbox-labeler ./cmd/mailbox-labeler

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata wget \
	&& adduser -D -u 1000 mailbox-labeler
COPY --from=build /out/mailbox-labeler /usr/local/bin/mailbox-labeler
USER mailbox-labeler
ENV MAILBOX_LABELER_CONFIG_DIR=/config \
	MAILBOX_LABELER_DATA_DIR=/data \
	MAILBOX_LABELER_LISTEN=:8080 \
	MAILBOX_LABELER_POLL=5s
EXPOSE 8080
VOLUME ["/config", "/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
	CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null || exit 1
ENTRYPOINT ["/usr/local/bin/mailbox-labeler"]
CMD ["serve"]
