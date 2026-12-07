# Builder Image
FROM golang:1.27.3-alpine

ENV GPG_FINGERPRINT=""

RUN apk add --no-cache \
    make \
    git \
    curl \
    gpg \
    gpg-agent

RUN go install github.com/goreleaser/goreleaser/v2@v2.4.8

CMD ["/bin/sh"]
