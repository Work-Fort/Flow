# SPDX-License-Identifier: GPL-2.0-only

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
    -ldflags "-s -w -X github.com/Work-Fort/Flow/cmd.Version=${VERSION}" \
    -o /out/flow .

FROM alpine:3.21
RUN apk add --no-cache ca-certificates
COPY --from=build /out/flow /usr/local/bin/flow
ENTRYPOINT ["flow"]
CMD ["daemon"]
