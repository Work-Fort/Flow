# SPDX-License-Identifier: GPL-2.0-only

FROM --platform=$BUILDPLATFORM node:22-alpine AS web-build
WORKDIR /src/web
RUN npm install -g pnpm@12
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
COPY --from=web-build /src/web/dist ./web/dist

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -tags ui -trimpath \
    -ldflags "-s -w -X github.com/Work-Fort/Flow/cmd.Version=${VERSION}" \
    -o /out/flow .

FROM alpine:3.21
RUN apk add --no-cache ca-certificates
COPY --from=build /out/flow /usr/local/bin/flow
ENTRYPOINT ["flow"]
CMD ["daemon"]
